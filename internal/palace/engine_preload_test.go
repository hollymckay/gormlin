package palace

import (
	"context"
	"io"
	"log/slog"
	"os"
	"testing"

	"github.com/jeffpierce/gormlin/internal/seam"
)

// preloadFixture returns a reopened Store whose database "big" is on disk
// with n memories and not loaded.
func preloadFixture(t *testing.T, n int) (*Store, string) {
	t.Helper()
	dir := t.TempDir()
	ctx := context.Background()
	quiet := slog.New(slog.NewTextHandler(io.Discard, nil))
	store, err := Open(ctx, dir, "main", quiet)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.CreateDatabase(writerCtx(primeAgent), seam.PalaceDatabaseCreate{CommandID: "create-big", Name: "big"}); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < n; i++ {
		m := saveMutation("big-" + string(rune('a'+i)))
		m.Database = "big"
		if _, err := store.MutateMemory(writerCtx(primeAgent), m); err != nil {
			t.Fatal(err)
		}
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := Open(ctx, dir, "main", quiet)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = reopened.Close() })
	// Open's citation sweep may load databases written since the last clean
	// point; wait for it, then drop big so it is not loaded.
	<-reopened.citeOpenSwept
	reopened.mu.Lock()
	reopened.forgetEngineLocked("big", "")
	reopened.mu.Unlock()
	return reopened, dir
}

func setPreloadHook(t *testing.T, hook func(string)) {
	previous := enginePreloadRead
	enginePreloadRead = hook
	t.Cleanup(func() { enginePreloadRead = previous })
}

// The read happens with the Store lock free, and the engine it publishes is
// the one a locked load would publish (same memories, same generation token).
func TestPreloadEngineReadsOutsideTheStoreLock(t *testing.T) {
	store, dir := preloadFixture(t, 5)
	free := false
	setPreloadHook(t, func(string) {
		if store.mu.TryLock() {
			free = true
			store.mu.Unlock()
		}
	})
	store.preloadEngine("big")
	if !free {
		t.Fatal("the Store lock was held while preloadEngine read the files")
	}
	store.mu.RLock()
	p := store.published["big"]
	store.mu.RUnlock()
	if p == nil || len(p.snap.Memories) != 5 {
		t.Fatalf("published after preload = %+v", p)
	}
	// A locked load of the same files gives the same generation token.
	other, err := Open(context.Background(), dir, "main", slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	other.mu.Lock()
	q, _, err := other.publishedLocked("big")
	other.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	if q.token != p.token || len(q.snap.Memories) != len(p.snap.Memories) {
		t.Fatalf("preloaded token %s (%d memories), locked load token %s (%d)", p.token, len(p.snap.Memories), q.token, len(q.snap.Memories))
	}
}

// A write that lands while preloadEngine reads is not lost: the write
// publishes the database first, so preloadEngine discards its stale read.
func TestPreloadEngineDiscardsAReadOvertakenByAWrite(t *testing.T) {
	store, _ := preloadFixture(t, 3)
	setPreloadHook(t, func(string) {
		m := saveMutation("big-during-preload")
		m.Database = "big"
		if _, err := store.MutateMemory(writerCtx(primeAgent), m); err != nil {
			t.Error(err)
		}
	})
	store.preloadEngine("big")
	store.mu.RLock()
	p := store.published["big"]
	store.mu.RUnlock()
	if p == nil || len(p.snap.Memories) != 4 {
		n := -1
		if p != nil {
			n = len(p.snap.Memories)
		}
		t.Fatalf("after a write during preload, published holds %d memories, want 4", n)
	}
}

// Files that need a repair write are left to the locked load: preloadEngine
// publishes nothing, and the next access cuts the torn tail.
func TestPreloadEngineLeavesATornJournalToTheLockedLoad(t *testing.T) {
	store, dir := preloadFixture(t, 2)
	f, err := os.OpenFile(journalPath(dir, "big"), os.O_WRONLY|os.O_APPEND, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.Write([]byte{0, 0, 1, 0, 9, 9, 9}); err != nil {
		t.Fatal(err)
	}
	f.Close()
	called := false
	setPreloadHook(t, func(string) { called = true })
	store.preloadEngine("big")
	store.mu.RLock()
	p := store.published["big"]
	store.mu.RUnlock()
	if p != nil || called {
		t.Fatalf("preload published %v (hook called %v) over a torn journal", p != nil, called)
	}
	store.mu.Lock()
	q, _, err := store.publishedLocked("big")
	store.mu.Unlock()
	if err != nil || len(q.snap.Memories) != 2 {
		t.Fatalf("locked load after a torn tail: %v", err)
	}
}
