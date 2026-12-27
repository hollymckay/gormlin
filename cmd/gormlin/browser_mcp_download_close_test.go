//go:build linux

package main

// browser_mcp_download_close_test.go covers download retirement.

import (
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// Class 3: a close before the end keeps nothing, an end before the close keeps the file, and Close waits for the save.
func TestBrowserMCPDownloadCloseAndEnd(t *testing.T) {
	root := resolvedTempDir(t)
	s := openTestDownloads(t, root)
	cancels := 0
	cancel := func() { cancels++ }

	closed := s.Begin("closed", "", 4)
	closed.Update(2, 4, cancel)
	writePart(t, closed.Path(), "", 4)
	closed.Cancel()
	closed.End(true)
	if got := downloadEnd(t, closed); got.Phase != browserMCPDownloadInterrupted || cancels != 1 || len(downloadNames(t, root)) != 0 {
		t.Fatalf("close first: %+v, %d cancels, %v", got, cancels, downloadNames(t, root))
	}
	writePart(t, closed.Path(), "", 4)
	closed.End(false)
	if _, err := os.Lstat(closed.Path()); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("a late interrupted end left its part")
	}
	underLock := false
	probe := func() {
		if s.mu.TryLock() {
			s.mu.Unlock()
		} else {
			underLock = true
		}
	}
	free := s.free
	s.free = func() (uint64, error) { probe(); return free() }
	s.log = slog.New(slog.NewTextHandler(writerFunc(probe), nil))
	size := s.size
	s.size = func(path string) int64 { probe(); return size(path) }
	locked := s.Begin("locked", "", 1)
	locked.Update(0, 1, func() {})
	// A part that cannot be removed has its size read and counted.
	if err := os.MkdirAll(filepath.Join(locked.Path(), "held"), 0o700); err != nil {
		t.Fatal(err)
	}
	locked.Cancel()
	if underLock {
		t.Fatal("the log, the free space or a size was reached under the store's lock")
	}
	if err := os.RemoveAll(locked.Path()); err != nil {
		t.Fatal(err)
	}
	s.free, s.size, s.log = free, size, downloadTestLog
	early := s.Begin("early", "", 4)
	early.Cancel()
	if early.Update(0, 4, cancel) || cancels != 2 {
		t.Fatalf("a first update after the close was not cancelled: %d cancels", cancels)
	}

	saving, release := make(chan struct{}), make(chan struct{})
	s.step = func(at string) {
		if at == "binned" {
			close(saving)
			<-release
		}
	}
	ended, running := s.Begin("ended", "", 4), s.Begin("running", "", 4)
	running.Update(1, 4, cancel)
	writePart(t, ended.Path(), "", 4)
	ended.End(true)
	select {
	case <-saving:
	case <-time.After(5 * time.Second):
		t.Fatal("the save did not start")
	}
	ended.Cancel()
	idle := s.Close()
	if got := downloadEnd(t, running); got.Phase != browserMCPDownloadInterrupted || cancels != 3 {
		t.Fatalf("Close left a running download: %+v, %d cancels", got, cancels)
	}
	if got := s.Begin("late", "", 1).State(); got.Phase == browserMCPDownloadRunning {
		t.Fatal("a closed store took a download")
	}
	select {
	case <-idle:
		t.Fatal("the store was idle while a save ran")
	default:
	}
	if got := ended.State().Phase; got != browserMCPDownloadSaving {
		t.Fatalf("an unsaved file is told as %v", got)
	}
	close(release)
	select {
	case <-idle:
	case <-time.After(5 * time.Second):
		t.Fatal("the store never went idle")
	}
	if got := ended.State(); got.Phase != browserMCPDownloadKept || len(downloadNames(t, root)) != 2 {
		t.Fatalf("end first: %+v, %v", got, downloadNames(t, root))
	}
}
