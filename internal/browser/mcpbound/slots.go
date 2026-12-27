//go:build linux

package mcpbound

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"syscall"
	"time"
)

const slots = 3

var rejected = errors.New("browser MCP engine: refused: started without a slot from a browser MCP front; run gormlin --no-window --browser-mcp")

type identity struct {
	Owner  string `json:"owner"`
	Front  int    `json:"front_pid"`
	Engine int    `json:"engine_pid"`
}
type record struct {
	identity
	Digest  string    `json:"token_sha256"`
	Started time.Time `json:"started_at"`
	Last    time.Time `json:"last_call_at"`
	Stop    string    `json:"stop_reason"`
}
type slot struct {
	dir   string
	index int
}

func (s slot) path(ext string) string {
	return filepath.Join(s.dir, "slots", strconv.Itoa(s.index)+ext)
}
func admission(home func(int) (string, error)) (string, error) {
	uid := os.Getuid()
	base, err := home(uid)
	if err != nil {
		return "", err
	}
	if !filepath.IsAbs(base) {
		return "", errors.New("browser MCP: account home must be absolute")
	}
	cache := filepath.Join(base, ".cache")
	dir := filepath.Join(cache, "gormlin-browser-mcp")
	for _, p := range []string{cache, dir, filepath.Join(dir, "slots")} {
		if err := os.Mkdir(p, 0700); err != nil && !os.IsExist(err) {
			return "", err
		}
		st, err := os.Lstat(p)
		if err != nil {
			return "", err
		}
		if !st.IsDir() || int(st.Sys().(*syscall.Stat_t).Uid) != uid {
			return "", fmt.Errorf("%s: expected a real directory owned by the current UID", p)
		}
		if p != cache && st.Mode() != os.ModeDir|0700 {
			return "", fmt.Errorf("%s: expected mode 0700", p)
		}
	}
	return dir, nil
}
func regular(path string, flags int) (*os.File, error) {
	f, err := os.OpenFile(path, flags|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0600)
	if err != nil {
		return nil, err
	}
	st, err := f.Stat()
	if err != nil || st.Mode() != 0600 || st.Sys().(*syscall.Stat_t).Nlink != 1 || int(st.Sys().(*syscall.Stat_t).Uid) != os.Getuid() {
		f.Close()
		return nil, fmt.Errorf("%s: expected private regular file", path)
	}
	return f, nil
}

// The directory lock serializes record replacement with end claims and log compaction.
func serial(dir string, fn func() error) error {
	f, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer f.Close()
	if err = syscall.Flock(int(f.Fd()), syscall.LOCK_EX); err != nil {
		return err
	}
	return fn()
}
func (s slot) lock() (*os.File, error) {
	f, err := regular(s.path(".lock"), os.O_CREATE|os.O_RDWR)
	if err != nil {
		return nil, err
	}
	err = syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
	if err != nil {
		f.Close()
		return nil, err
	}
	return f, nil
}
func (s slot) read() (r record, err error) {
	f, err := regular(s.path(".json"), os.O_RDONLY)
	if err != nil {
		return r, err
	}
	defer f.Close()
	err = json.NewDecoder(io.LimitReader(f, 4096)).Decode(&r)
	return
}
func (s slot) save(r record) error {
	tmp := s.path(".aside")
	f, err := regular(tmp, os.O_CREATE|os.O_WRONLY)
	if err != nil {
		return err
	}
	if err = f.Truncate(0); err == nil {
		err = json.NewEncoder(f).Encode(r)
	}
	closeErr := f.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	return os.Rename(tmp, s.path(".json"))
}
func (s slot) update(pid int, fn func(*record)) error {
	return serial(s.dir, func() error {
		r, err := s.read()
		if err != nil {
			return err
		}
		if r.Front != os.Getpid() || r.Engine != pid {
			return rejected
		}
		fn(&r)
		return s.save(r)
	})
}
func digest(b []byte) string { sum := sha256.Sum256(b); return hex.EncodeToString(sum[:]) }

type engineRun struct {
	slot
	lockFile *os.File
	cmd      *exec.Cmd
	input    io.WriteCloser
	output   io.ReadCloser
}

func (f Front) start(dir, owner string) (*engineRun, error) {
	for i := range slots {
		s := slot{dir, i}
		var lock *os.File
		err := serial(dir, func() error { var x error; lock, x = s.lock(); return x })
		if errors.Is(err, syscall.EWOULDBLOCK) {
			continue
		}
		if err != nil {
			return nil, err
		}
		e := &engineRun{slot: s, lockFile: lock, cmd: f.Command()}
		if err = e.launch(owner, f.Now()); err != nil {
			lock.Close()
			return nil, err
		}
		return e, nil
	}
	now := f.Now()
	return nil, serial(dir, func() error {
		return (slot{dir, -1}).log(record{identity: identity{owner, os.Getpid(), 0}, Started: now, Last: now}, now, "count", false)
	})
}
func (e *engineRun) launch(owner string, now time.Time) error {
	if err := e.end(now, "error", false); err != nil {
		return err
	}
	read, write, err := os.Pipe()
	if err != nil {
		return err
	}
	defer read.Close()
	defer write.Close()
	var secret [32]byte
	rand.Read(secret[:])
	defer clear(secret[:])
	e.cmd.ExtraFiles = []*os.File{e.lockFile, read}
	if e.input, err = e.cmd.StdinPipe(); err != nil {
		return err
	}
	if e.output, err = e.cmd.StdoutPipe(); err != nil {
		e.input.Close()
		return err
	}
	if err = e.cmd.Start(); err != nil {
		return err
	}
	r := record{identity: identity{owner, os.Getpid(), e.cmd.Process.Pid}, Digest: digest(secret[:]), Started: now, Last: now}
	// The pipe publishes the credential only after the child PID is durable in the record.
	err = serial(e.dir, func() error { return e.save(r) })
	if err == nil {
		_, err = write.Write(secret[:])
	}
	if err != nil {
		write.Close()
		e.input.Close()
		e.cmd.Wait()
		return err
	}
	return nil
}

// Accept consumes descriptors 3 and 4 before any engine boot code runs.
func Accept(home func(int) (string, error)) (func(bool), error) {
	dir, err := admission(home)
	if err != nil {
		return nil, rejected
	}
	var st syscall.Stat_t
	if syscall.Fstat(3, &st) != nil || st.Mode&syscall.S_IFMT != syscall.S_IFREG || syscall.Fstat(4, &st) != nil || st.Mode&syscall.S_IFMT != syscall.S_IFIFO {
		return nil, rejected
	}
	syscall.CloseOnExec(3)
	syscall.CloseOnExec(4)
	lock := os.NewFile(3, "slot")
	var secret [32]byte
	defer clear(secret[:])
	if syscall.SetNonblock(4, true) != nil {
		return nil, rejected
	}
	// A deadline also bounds a manually supplied pipe whose writer never closes.
	reader := os.NewFile(4, "handoff reader")
	defer reader.Close()
	if reader.SetReadDeadline(time.Now().Add(5*time.Second)) != nil {
		return nil, rejected
	}
	if _, err = io.ReadFull(reader, secret[:]); err != nil {
		return nil, rejected
	}
	info, err := lock.Stat()
	if err != nil {
		return nil, rejected
	}
	for i := range slots {
		s := slot{dir, i}
		path, err := os.Lstat(s.path(".lock"))
		if err != nil || !os.SameFile(info, path) {
			continue
		}
		other, err := s.lock()
		if other != nil {
			other.Close()
		}
		if !errors.Is(err, syscall.EWOULDBLOCK) || syscall.Flock(3, syscall.LOCK_EX|syscall.LOCK_NB) != nil {
			return nil, rejected
		}
		r, err := s.read()
		if err != nil || r.Front != os.Getppid() || r.Engine != os.Getpid() || subtle.ConstantTimeCompare([]byte(r.Digest), []byte(digest(secret[:]))) != 1 {
			return nil, rejected
		}
		return func(clean bool) {
			defer lock.Close()
			if s.end(time.Now(), "disconnect", clean) != nil {
				fmt.Fprintln(os.Stderr, "browser MCP: cannot record engine exit")
			}
		}, nil
	}
	return nil, rejected
}
