//go:build linux

package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"syscall"
	"time"
)

// save turns the part into a pair; it is kept only once the folder's last sync has succeeded.
func (s *browserMCPDownloads) save(d *browserMCPDownload) {
	phase, reason := browserMCPDownloadInterrupted, ""
	part := d.Path()
	base := filepath.Join(s.dir, d.state.ID)
	bin, record, tmp := base+".bin", base+".json", base+".json.tmp"
	// step is the word an interrupted save logs: part, record or sync.
	step := "part"
	stays := false
	size, sum, sealed, reason, err := s.seal(d, part)
	if reason != "" {
		phase = browserMCPDownloadRefused
	}
	if err == nil && reason == "" {
		err = os.Rename(part, bin)
		// The name must still hold the file that was hashed.
		if err == nil {
			var now fs.FileInfo
			if now, err = os.Lstat(bin); err == nil && !os.SameFile(sealed, now) {
				err = errors.New("the part was replaced")
			}
			if err != nil {
				if rm := os.Remove(bin); rm != nil && !errors.Is(rm, fs.ErrNotExist) {
					stays = true
				}
			}
		}
	}
	binned := err == nil && reason == ""
	if binned {
		s.step("binned")
		step = "record"
		err = s.writeRecord(tmp, browserMCPDownloadRecord{ID: d.state.ID, Name: d.state.Name, Size: size, SHA256: sum,
			Type: d.state.Type, Time: time.Now().UTC()})
		if err == nil {
			err = os.Rename(tmp, record)
		}
		if err == nil {
			s.step("recorded")
			step = "sync"
			err = s.syncDir(s.dir)
		}
		if err == nil {
			phase = browserMCPDownloadKept
		}
	}
	if phase != browserMCPDownloadKept {
		d.removePart()
		if binned {
			// The record goes first, so no crash leaves a record that names no file.
			_ = os.Remove(tmp)
			_ = os.Remove(record)
			if err := os.Remove(bin); err != nil && !errors.Is(err, fs.ErrNotExist) {
				stays = true
			}
			_ = s.syncDir(s.dir)
		}
	}
	if phase == browserMCPDownloadInterrupted {
		s.log.Warn("browser MCP download not saved", "module", "browser", "receipt", true, "id", d.state.ID, "step", step)
	}
	left := int64(0)
	if stays {
		left = s.size(bin)
	}
	s.mu.Lock()
	switch {
	case phase == browserMCPDownloadKept:
		s.files++
		s.bytes += size
	case stays:
		s.count(left)
	}
	logged := s.settle(d, phase, reason)
	s.mu.Unlock()
	logged()
}

// seal checks, hashes and syncs the finished part, never following a link or waiting on a pipe.
func (s *browserMCPDownloads) seal(d *browserMCPDownload, part string) (size int64, sum string, info fs.FileInfo, reason string, err error) {
	f, err := os.OpenFile(part, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return 0, "", nil, "", err
	}
	defer f.Close()
	info, err = f.Stat()
	if err != nil {
		return 0, "", nil, "", err
	}
	if st, ok := info.Sys().(*syscall.Stat_t); !ok || !info.Mode().IsRegular() || st.Nlink != 1 {
		return 0, "", nil, "", errors.New("the part is not a single regular file")
	}
	size = info.Size()
	free := s.room()
	s.mu.Lock()
	reason = s.over(d, size, free)
	d.state.Received, d.state.Total = size, size
	s.mu.Unlock()
	if reason != "" {
		return size, "", nil, reason, nil
	}
	if err := f.Chmod(0o600); err != nil {
		return 0, "", nil, "", err
	}
	h := sha256.New()
	if n, err := io.Copy(h, io.LimitReader(f, size+1)); err != nil || n != size {
		return 0, "", nil, "", errors.New("the part changed while it was read")
	}
	return size, hex.EncodeToString(h.Sum(nil)), info, "", s.sync(f)
}

func (s *browserMCPDownloads) writeRecord(path string, record browserMCPDownloadRecord) error {
	raw, err := json.Marshal(record)
	if err != nil {
		return err
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL|syscall.O_NOFOLLOW, 0o600)
	if err != nil {
		return err
	}
	defer f.Close()
	if _, err := f.Write(raw); err != nil {
		return err
	}
	s.step("record_written")
	return s.sync(f)
}
