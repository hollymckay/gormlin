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
	"reflect"
	"strings"
	"testing"

	"github.com/jeffpierce/gormlin/internal/seam"
)

func walActions(t *testing.T, path string) map[string]int {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	_, frames, _, validEnd, err := parseJournal(raw)
	if err != nil || validEnd != len(raw) {
		t.Fatalf("journal does not parse whole: valid to %d of %d, %v", validEnd, len(raw), err)
	}
	out := map[string]int{}
	for _, frame := range frames {
		out[frame.Action]++
	}
	return out
}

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

// TestStateFramesSurviveACrashAndFoldAtClose: an operator embed, an index run
// with its automatic embeds, and an automatic job update each append a state
// frame and leave the snapshot file alone; the files a crash leaves reopen to
// exactly the published engine; Close folds every state frame into the
// snapshot (one INFO, trigger=close) and leaves a journal with no frame.
func TestStateFramesSurviveACrashAndFoldAtClose(t *testing.T) {
	ctx := context.Background()
	store, dir, logs := stateTestStore(t)
	a := engineTestSave(t, store, "a", "alpha", "alpha body")
	engineTestSave(t, store, "b", "beta", "beta body")
	before, err := os.Stat(filepath.Join(dir, "main.gob"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.EmbedMemory(ctx, seam.PalaceEmbedRequest{CommandID: "embed-a", Database: "main", MemoryID: a}); err != nil {
		t.Fatal(err)
	}
	holdOffRunFolds(store, "main") // the run's end would fold its frames (foldAfterIndexRunLocked)
	if err := engineTestIndexRun(ctx, store); err != nil {
		t.Fatal(err)
	}
	c := engineTestSave(t, store, "c", "gamma", "gamma body") // no worker attached: its job stays queued
	published, _ := publishedNow(store, "main")
	if _, err := newIndexService(ctx, store).settleAuto("main", c, published.AutoEmbeds[c], "failed", "test_failure"); err != nil {
		t.Fatal(err)
	}
	after, err := os.Stat(filepath.Join(dir, "main.gob"))
	if err != nil || !sameFileStamp(before, after) {
		t.Fatalf("an embed, index run or job update rewrote the snapshot (%v)", err)
	}
	actions := walActions(t, journalPath(dir, "main"))
	if actions[frameKindEmbed] < 3 || actions[frameKindIndexRun] < 2 || actions[frameKindAutoEmbed] != 1 {
		t.Fatalf("journal frames by action = %v", actions)
	}
	if !strings.Contains(logs.String(), "persisted=wal_frame wal_sequence=") || !strings.Contains(logs.String(), "action=index_run") {
		t.Fatalf("the receipts do not say how the state was persisted:\n%s", logs.String())
	}
	published, _ = publishedNow(store, "main")
	want := engineImage(t, published)
	if len(want.Memories[a].Vector) == 0 || want.AutoEmbeds[c].State != "failed" || len(want.IndexRuns) != 1 {
		t.Fatalf("the published engine lacks the state the test made: %+v", want.AutoEmbeds)
	}
	if got, _ := reopenImage(t, crashCopy(t, dir)); !reflect.DeepEqual(got, want) {
		t.Fatalf("the files a crash leaves reopen to a different engine: %s differs", firstEngineDifference(got, want))
	}

	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	if actions := walActions(t, journalPath(dir, "main")); len(actions) != 0 {
		t.Fatalf("Close left journal frames: %v", actions)
	}
	if n := strings.Count(logs.String(), "msg=\"palace checkpoint\" module=palace operation=checkpoint database=main trigger=close"); n != 1 {
		t.Fatalf("Close did not write one checkpoint INFO with trigger=close (%d):\n%s", n, logs.String())
	}
	if got, _ := reopenImage(t, dir); !reflect.DeepEqual(got, want) {
		t.Fatalf("after Close the Palace reopens to a different engine: %s differs", firstEngineDifference(got, want))
	}
}

// TestTornStateFrameIsCutAtReopen: an embed whose frame reaches disk only in
// part fails, and the files it leaves reopen without that vector and with
// nothing else lost; the store that saw the failure reloads and the retried
// embed lands.
func TestTornStateFrameIsCutAtReopen(t *testing.T) {
	ctx := context.Background()
	store, dir, logs := stateTestStore(t)
	a := engineTestSave(t, store, "a", "alpha", "alpha body")
	b := engineTestSave(t, store, "b", "beta", "beta body")
	published, _ := publishedNow(store, "main")
	want := engineImage(t, published)
	store.mu.Lock()
	store.ckpt.appendFault = func(_, action string, appended []byte) []byte {
		if action == frameKindEmbed {
			return appended[:len(appended)/2]
		}
		return nil
	}
	store.mu.Unlock()
	if _, err := store.EmbedMemory(ctx, seam.PalaceEmbedRequest{CommandID: "torn", Database: "main", MemoryID: a}); err == nil {
		t.Fatal("an embed whose frame was cut short succeeded")
	}
	store.mu.Lock()
	store.ckpt.appendFault = nil
	store.mu.Unlock()
	got, reopenLog := reopenImage(t, crashCopy(t, dir))
	if !reflect.DeepEqual(got, want) || !strings.Contains(reopenLog, "journal_repaired=true") {
		t.Fatalf("reopen after a torn frame: %q differs, log:\n%s", firstEngineDifference(got, want), reopenLog)
	}
	if _, err := store.EmbedMemory(ctx, seam.PalaceEmbedRequest{CommandID: "retried", Database: "main", MemoryID: a}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(logs.String(), "cause=journal_uncertain") {
		t.Fatalf("the store did not reload after the torn append:\n%s", logs.String())
	}
	published, _ = publishedNow(store, "main")
	if len(published.Memories[a].Vector) == 0 || published.Memories[b] == nil {
		t.Fatal("the retried embed did not land")
	}
	if got, _ := reopenImage(t, crashCopy(t, dir)); !reflect.DeepEqual(got, engineImage(t, published)) {
		t.Fatal("after the retry the files reopen to a different engine")
	}
}
