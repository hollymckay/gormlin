package palace

import (
	"bytes"
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Open returns, and other databases answer, while the sweep is still reading
// a database written since the clean point; that read holds no Store lock,
// and the sweep then lands on the preloaded engine. On f86e3805 Open itself
// read the files (vgc: 61.6 s), so nothing Palace-backed answered at boot.
func TestOpenReturnsBeforeItsCitationSweepReadsTheFiles(t *testing.T) {
	_, dir := preloadFixture(t, 3)
	// big written since the clean point, as vgc was by an index run.
	later := time.Now().Add(time.Minute)
	for _, path := range []string{filepath.Join(dir, "big.gob"), journalPath(dir, "big")} {
		if err := os.Chtimes(path, later, later); err != nil {
			t.Fatal(err)
		}
	}
	var logs bytes.Buffer
	log := slog.New(slog.NewTextHandler(&logs, nil))
	reading, release := make(chan struct{}), make(chan struct{})
	free := false
	var store *Store
	setPreloadHook(t, func(database string) {
		if database != "big" {
			return
		}
		close(reading)
		<-release
	})
	opened := make(chan error, 1)
	go func() {
		var err error
		store, err = Open(context.Background(), dir, "main", log)
		opened <- err
	}()
	select {
	case err := <-opened:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(10 * time.Second):
		close(release)
		t.Fatal("Open waited for the citation sweep's file read")
	}
	t.Cleanup(func() { _ = store.Close() })
	select {
	case <-reading:
	case <-time.After(10 * time.Second):
		t.Fatal("the open sweep never read big")
	}
	if store.mu.TryLock() {
		free = true
		store.mu.Unlock()
	}
	_, _ = store.ReadMemory(writerCtx(primeAgent), "main", 1) // answers (not found) while big is read
	close(release)
	<-store.citeOpenSwept
	if !free {
		t.Fatal("the Store lock was held while the sweep read big's files")
	}
	text := logs.String()
	if !strings.Contains(text, "database=big cause=not_loaded_preloaded") {
		t.Fatalf("big was not loaded through the preload:\n%s", text)
	}
	if !strings.Contains(text, `msg="palace citation edges sweep" `) || !strings.Contains(text, "trigger=open") {
		t.Fatalf("no open sweep receipt:\n%s", text)
	}
	store.mu.Lock()
	owed, running := !store.cite.sweepFrom.IsZero(), store.cite.running
	store.mu.Unlock()
	if owed || running {
		t.Fatalf("after the open sweep: sweep owed %t, retry loop running %t; want neither", owed, running)
	}
}

// waitOpenSweep waits for s's Open-time citation sweep; a test that reads
// engines, the catalog or the files right after Open needs it ended.
func waitOpenSweep(t testing.TB, s *Store) {
	t.Helper()
	select {
	case <-s.citeOpenSwept:
	case <-time.After(30 * time.Second):
		t.Fatal("Open's citation sweep did not end within 30s")
	}
}

// Close waits for Open's citation sweep: a sweep still reading a database's
// files when Close returned could repair or write them after the caller had
// moved on (TestReviewExternalChangesAndTornTail's temp dir was not empty at
// cleanup, 4 to 7 runs in 40).
func TestCloseWaitsForTheOpenCitationSweep(t *testing.T) {
	_, dir := preloadFixture(t, 3)
	later := time.Now().Add(time.Minute)
	for _, path := range []string{filepath.Join(dir, "big.gob"), journalPath(dir, "big")} {
		if err := os.Chtimes(path, later, later); err != nil {
			t.Fatal(err)
		}
	}
	reading, release := make(chan struct{}), make(chan struct{})
	setPreloadHook(t, func(database string) {
		if database != "big" {
			return
		}
		close(reading)
		<-release
	})
	store, err := Open(context.Background(), dir, "main", slog.New(slog.NewTextHandler(&bytes.Buffer{}, nil)))
	if err != nil {
		t.Fatal(err)
	}
	select {
	case <-reading:
	case <-time.After(10 * time.Second):
		close(release)
		t.Fatal("the open sweep never read big")
	}
	closed := make(chan error, 1)
	go func() { closed <- store.Close() }()
	select {
	case <-closed:
		close(release)
		t.Fatal("Close returned while Open's citation sweep was still reading big")
	case <-time.After(200 * time.Millisecond):
	}
	close(release)
	select {
	case err := <-closed:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("Close did not return after the sweep's read ended")
	}
	select {
	case <-store.citeOpenSwept:
	default:
		t.Fatal("Close returned before Open's citation sweep ended")
	}
}
