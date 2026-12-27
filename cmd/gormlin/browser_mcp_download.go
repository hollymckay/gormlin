//go:build linux

package main

// browser_mcp_download.go -- a bound profile's store of kept downloads,
// <profile root>/downloads, one <id>.bin and <id>.json pair per file. The
// caller holds the profile's lock from open until Close's channel closes.
// The site's name and type are data in the record, never part of a path.

import (
	"errors"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"sync"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

const (
	browserMCPDownloadFileMax  = int64(200 << 20)
	browserMCPDownloadStoreMax = int64(1 << 30)
	browserMCPDownloadFiles    = 200
	browserMCPDownloadActive   = 4
	// browserMCPDownloadReserve stays free on the store's disk, which the cookie save needs too.
	browserMCPDownloadReserve = uint64(2 << 30)
	browserMCPDownloadEntries = 1000
	browserMCPDownloadName    = 120

	// The words of the cap that refused a download.
	browserMCPDownloadTooBig = "over 200 MiB a file"
	browserMCPDownloadFull   = "the store is full (1 GiB or 200 files) and the user must clear it"
	browserMCPDownloadBusy   = "4 are running"
	browserMCPDownloadNoRoom = "too little free disk"
)

var browserMCPDownloadEntry = regexp.MustCompile(`^([0-9a-f]{16})\.(bin|json)$`)

type browserMCPDownloadPhase int

const (
	browserMCPDownloadRunning     browserMCPDownloadPhase = iota
	browserMCPDownloadSaving                              // received, not yet kept
	browserMCPDownloadKept                                // whole and synced
	browserMCPDownloadRefused                             // Reason names the cap
	browserMCPDownloadInterrupted                         // nothing was kept
)

// browserMCPDownloadState is what may be told of a download; Total is 0 when the length is unknown.
type browserMCPDownloadState struct {
	Phase                  browserMCPDownloadPhase
	ID, Name, Type, Reason string
	Received, Total        int64
}

// browserMCPDownloadRecord is <id>.json.
type browserMCPDownloadRecord struct {
	ID     string    `json:"id"`
	Name   string    `json:"name"`
	Size   int64     `json:"size"`
	SHA256 string    `json:"sha256"`
	Type   string    `json:"type"`
	Time   time.Time `json:"time"`
}

type browserMCPDownloads struct {
	dir string
	log *slog.Logger
	// free reads the bytes an unprivileged writer may still use on the store's disk.
	free func() (uint64, error)
	// size reads the bytes of a file that stays, 0 when it cannot be read.
	size func(string) int64
	// sync makes a file or folder durable.
	sync func(*os.File) error
	// step names each durable point of a save as it is passed.
	step func(string)

	mu sync.Mutex
	// active holds each running or saving download; its length is bounded by browserMCPDownloadActive.
	active map[*browserMCPDownload]bool
	// files and bytes count what the folder holds.
	files  int
	bytes  int64
	closed bool
	saves  sync.WaitGroup
	// saving admits one save at a time.
	saving sync.Mutex
}

type browserMCPDownload struct {
	store *browserMCPDownloads
	done  chan struct{}
	// state, cancel and stuck are guarded by store.mu.
	state  browserMCPDownloadState
	cancel func()
	// stuck is set once a part that cannot be removed is counted.
	stuck bool
}

// openBrowserMCPDownloads makes and sweeps the profile's folder and counts it; an error means downloads are off.
func openBrowserMCPDownloads(root string, log *slog.Logger) (*browserMCPDownloads, error) {
	s := &browserMCPDownloads{dir: filepath.Join(root, "downloads"), log: log, sync: (*os.File).Sync,
		step: func(string) {}, active: map[*browserMCPDownload]bool{}}
	s.free = func() (uint64, error) {
		var st unix.Statfs_t
		if err := unix.Statfs(s.dir, &st); err != nil {
			return 0, err
		}
		return st.Bavail * uint64(st.Bsize), nil
	}
	s.size = func(path string) int64 {
		info, err := os.Lstat(path)
		if err != nil {
			return 0
		}
		return info.Size()
	}
	if err := s.claim(root); err != nil {
		log.Warn("browser MCP downloads are off", "module", "browser", "receipt", true, "cause", "folder_unsafe_or_unreadable")
		return nil, errors.New("browser MCP: the download store is unavailable")
	}
	return s, nil
}

func (s *browserMCPDownloads) claim(root string) error {
	if err := os.Mkdir(s.dir, 0o700); err != nil && !errors.Is(err, fs.ErrExist) {
		return err
	}
	info, err := os.Lstat(s.dir)
	if err != nil {
		return err
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok || !info.IsDir() || int(st.Uid) != os.Geteuid() || info.Mode().Perm()&^0o700 != 0 {
		return errors.New("the folder is not private to this account")
	}
	if err := s.syncDir(root); err != nil {
		return err
	}
	f, err := os.Open(s.dir)
	if err != nil {
		return err
	}
	defer f.Close()
	// Nothing is removed until the whole folder is read.
	entries, err := f.ReadDir(browserMCPDownloadEntries + 1)
	if (err != nil && !errors.Is(err, io.EOF)) || len(entries) > browserMCPDownloadEntries {
		return errors.New("the folder cannot be listed whole")
	}
	names := map[string]bool{}
	for _, e := range entries {
		names[e.Name()] = true
	}
	for name := range names {
		m := browserMCPDownloadEntry.FindStringSubmatch(name)
		path := filepath.Join(s.dir, name)
		if (m == nil || !names[m[1]+".bin"] || !names[m[1]+".json"]) && os.RemoveAll(path) == nil {
			continue
		}
		// A pair's record is not counted; everything else that stays is, readable or not.
		if m != nil && m[2] == "json" && names[m[1]+".bin"] {
			continue
		}
		s.count(s.size(path))
	}
	return nil
}

// count adds a file of size bytes that stays in the folder to the caps.
func (s *browserMCPDownloads) count(size int64) {
	s.files++
	s.bytes += size
}

func (s *browserMCPDownloads) syncDir(dir string) error {
	f, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer f.Close()
	return s.sync(f)
}

// Dir is the store's folder.
func (s *browserMCPDownloads) Dir() string { return s.dir }

// room is the free bytes, read before s.mu; unread is none, which refuses.
func (s *browserMCPDownloads) room() uint64 {
	free, err := s.free()
	if err != nil {
		return 0
	}
	return free
}
