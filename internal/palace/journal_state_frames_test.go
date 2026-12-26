//go:build !palacescale

package palace

// journal_state_frames_test.go — the state frames that replaced the
// per-embed snapshot rewrite (gormlin_bugs:580 cost 3) are durable on their
// own, survive a crash exactly, and are gone from the journal after a clean
// Close (rollback safety for the wave 2 build).

import (
	"context"
	"log/slog"
	"os"
	"path/filepath"

	"testing"
)

// crashCopy copies a Palace directory's files as they are now, which is what
// a process killed now leaves: every frame is synced before its commit
// returns and every snapshot or journal replacement is a rename.
func crashCopy(t *testing.T, dir string) string {
	t.Helper()
	to := t.TempDir()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if !entry.Type().IsRegular() {
			continue
		}
		raw, err := os.ReadFile(filepath.Join(dir, entry.Name()))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(to, entry.Name()), raw, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return to
}

// reopenImage opens dir in a fresh Store and returns an image of main as it
// loads, and that Store's log.
func reopenImage(t *testing.T, dir string) (*snapshotData, string) {
	t.Helper()
	var logs syncBuffer
	store, err := Open(context.Background(), dir, "main", slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug})))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	store.mu.Lock()
	engine, err := store.loadEngineLocked("main")
	store.mu.Unlock()
	if err != nil {
		t.Fatalf("reopen %s: %v", dir, err)
	}
	return engineImage(t, engine), logs.String()
}

func stateTestStore(t *testing.T) (*Store, string, *syncBuffer) {
	t.Helper()
	dir := t.TempDir()
	logs := &syncBuffer{}
	store, err := Open(context.Background(), dir, "main", slog.New(slog.NewTextHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug})))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	store.ConfigureEmbedding(EmbeddingConfig{Revision: 1, OllamaURL: engineTestServer(t).URL, Model: "test-embed:latest", TimeoutSeconds: 10})
	return store, dir, logs
}
