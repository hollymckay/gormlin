package usagelog

// log_held.go covers disk-backed pending entries.

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/jeffpierce/gormlin/internal/filestore"
)

// hold allocates after the last surviving name, not the count, because a drain can stop halfway.
func (l *Log) hold(line Line, cause error, uncertain bool) error {
	if err := validateReplay(line); err != nil {
		return l.gap(line, err)
	}
	if len(l.held) >= maxHeldLines {
		return l.gap(line, fmt.Errorf("staging limit of %d lines reached: %w", maxHeldLines, cause))
	}
	var seq uint64
	if n := len(l.held); n > 0 {
		last := l.held[n-1]
		var err error
		seq, err = strconv.ParseUint(strings.TrimSuffix(last, ".json"), 10, 64)
		if err != nil || seq == ^uint64(0) || last != fmt.Sprintf("%020d.json", seq) {
			return l.gap(line, fmt.Errorf("invalid staging sequence %q", last))
		}
	}
	name := fmt.Sprintf("%020d.json", seq+1)
	if err := l.files.WriteJSON(heldDir+"/"+name, line); err != nil {
		return l.gap(line, err)
	}
	l.held = append(l.held, name)
	decision, effect := "not_written", "this usage line is staged on disk for replay"
	if uncertain {
		decision, effect = "uncertain", "this usage line may or may not be in the month file; it is staged on disk for replay"
	}
	fields := []any{"module", "usage", "path", Path(line.At), "kind", line.Kind, "decision", decision, "held_lines", len(l.held), "effect", effect, "cause", cause.Error()}
	l.log.Error("usage: append failed", append(fields, line.identity().fields()...)...)
	return nil
}

type invalidHeld struct{ error }

func (l *Log) readHeld(name string) (Line, error) {
	var line Line
	rel := heldDir + "/" + name
	if err := l.files.ReadJSON(rel, &line); err != nil {
		var bound *filestore.FileBoundError
		if errors.As(err, &bound) {
			return Line{}, invalidHeld{bound}
		}
		// ReadJSON prefixes every decoder error, including time errors that quote the input.
		if strings.HasPrefix(err.Error(), "decode "+rel+": ") {
			return Line{}, invalidHeld{errors.New("cannot decode staged line")}
		}
		return Line{}, err
	}
	if line.At.IsZero() {
		return Line{}, invalidHeld{errors.New("staged line has no time")}
	}
	if err := validateReplay(line); err != nil {
		return Line{}, invalidHeld{err}
	}
	return line, nil
}

func (l *Log) rejectHeld(name string, cause error) error {
	src, err := l.files.Path(heldDir + "/" + name)
	if err != nil {
		return err
	}
	dir := filepath.Join(filepath.Dir(src), "rejected")
	if err := os.Mkdir(dir, 0700); errors.Is(err, os.ErrExist) {
		info, err := os.Lstat(dir)
		if err != nil {
			return err
		}
		if !info.IsDir() {
			return errors.New("usage/held/rejected is not a directory")
		}
	} else if err != nil {
		return err
	}
	base := filepath.Join(dir, name)
	for n := 0; ; n++ {
		dst := base
		if n > 0 {
			dst += "." + strconv.Itoa(n)
		}
		// Rename replaces its destination, so claim an unused name before moving evidence.
		claim, err := os.OpenFile(dst, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
		if errors.Is(err, os.ErrExist) {
			continue
		}
		if err != nil {
			return err
		}
		if err = claim.Close(); err == nil {
			err = os.Rename(src, dst)
		}
		if err != nil {
			return errors.Join(err, os.Remove(dst))
		}
		l.log.Error("usage: staged file rejected", "name", name, "cause", cause.Error())
		return nil
	}
}

// flushHeld stops on I/O failure so later writes cannot overtake a recoverable line.
func (l *Log) flushHeld() error {
	l.held = nil
	dir, err := l.files.Path(heldDir)
	if err != nil {
		return err
	}
	// List hides dotfiles, but every noncanonical filename belongs in rejected.
	entries, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	var valid []string
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		name := entry.Name()
		seq, err := strconv.ParseUint(strings.TrimSuffix(name, ".json"), 10, 64)
		if err != nil || name != fmt.Sprintf("%020d.json", seq) {
			if err := l.rejectHeld(name, errors.New("invalid staging filename")); err != nil {
				return err
			}
			continue
		}
		valid = append(valid, name)
	}
	l.held = valid
	for len(l.held) > 0 {
		name := l.held[0]
		line, err := l.readHeld(name)
		if _, invalid := err.(invalidHeld); invalid {
			if err := l.rejectHeld(name, err); err != nil {
				return err
			}
			l.held = l.held[1:]
			continue
		}
		if err != nil {
			return err
		}
		path := Path(line.At)
		// A crash after append but before durable removal leaves both copies.
		found, err := l.files.ContainsJSONL(path, line)
		if err != nil {
			return err
		}
		if found {
			// An uncertain write can be readable before its sync, so keep the staged copy until sync succeeds.
			abs, err := l.files.Path(path)
			if err != nil {
				return err
			}
			file, err := os.OpenFile(abs, os.O_WRONLY, 0)
			if err != nil {
				return err
			}
			err = file.Sync()
			closeErr := file.Close()
			if err != nil || closeErr != nil {
				return errors.Join(err, closeErr)
			}
		} else {
			if err := l.files.AppendJSONL(path, line); err != nil {
				return err
			}
		}
		if err := l.files.Remove(heldDir + "/" + name); err != nil {
			return err
		}
		l.held = l.held[1:]
		decision := "written"
		if found {
			decision = "already_present"
		}
		fields := []any{"module", "usage", "path", path, "kind", line.Kind, "decision", decision}
		l.log.Info("usage: held line appended", append(fields, line.identity().fields()...)...)
	}
	return nil
}

// WriteHeldAtExit is flushHeld once more before the process ends. It waits no
// longer than bound, also for another write that has the log; its error is then
// context.DeadlineExceeded and that write is still running.
func (l *Log) WriteHeldAtExit(bound time.Duration) error {
	done := make(chan error, 1)
	go func() {
		l.mu.Lock()
		defer l.mu.Unlock()
		done <- l.flushHeld()
	}()
	select {
	case err := <-done:
		return err
	case <-time.After(bound):
		return fmt.Errorf("a usage write was still running after %s: %w", bound, context.DeadlineExceeded)
	}
}
