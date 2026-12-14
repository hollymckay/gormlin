package palace

// engine_review_external_test.go — the reviewer's checks of how the published
// engine notices files changed outside the Store (engine_review item 3) and how
// a torn journal tail appended while it is open is repaired (item 2). The one
// known blind spot, a same-size in-place rewrite whose mtime is put back, is
// logged, not asserted: size, mtime and file index all still match the record.

import (
	"bytes"
	"context"
	"crypto/sha256"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func reviewStore(t *testing.T, dir string, logs *syncBuffer) *Store {
	t.Helper()
	store, err := Open(context.Background(), dir, "main", slog.New(slog.NewTextHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug})))
	if err != nil {
		t.Fatal(err)
	}
	// Close ends Open's background citation sweep before the temp dir is
	// removed; left open, its catalog write raced the removal.
	t.Cleanup(func() { _ = store.Close() })
	return store
}

func reviewRead(t *testing.T, store *Store, id int64) string {
	t.Helper()
	got, err := store.ReadMemory(context.Background(), "main", id)
	if err != nil {
		t.Fatalf("read %d: %v", id, err)
	}
	return got.Content
}

func TestReviewExternalChangesAndTornTail(t *testing.T) {
	dir, other := t.TempDir(), t.TempDir()
	var logs, otherLogs syncBuffer
	store := reviewStore(t, dir, &logs)
	id := engineTestSave(t, store, "own", "own", "AAAA-own-content")
	reviewRead(t, store, id)

	// 1. A different database copied over both files (in place: same file
	// index, new size and mtime) is reloaded once, naming the snapshot.
	theirs := reviewStore(t, other, &otherLogs)
	theirID := engineTestSave(t, theirs, "theirs", "theirs", "copied in from another palace")
	engineTestSave(t, theirs, "theirs-2", "theirs two", "second row")
	for _, name := range []string{"main.gob", "main.gob.wal"} {
		raw, err := os.ReadFile(filepath.Join(other, name))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, name), raw, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	mark := len(logs.String())
	for i := 0; i < 3; i++ {
		if got := reviewRead(t, store, theirID); got != "copied in from another palace" {
			t.Fatalf("after the copy, read %d = %q", i, got)
		}
	}
	copied := logs.String()[mark:]
	if n := strings.Count(copied, "engine reloaded"); n != 1 || !strings.Contains(copied, "changed_file=main.gob\n") {
		t.Fatalf("copy over: %d reload INFOs, want 1 naming main.gob:\n%s", n, copied)
	}
	t.Logf("copy over: %s", firstLine(copied, "engine reloaded"))

	// 2. A torn tail appended while the Store is open: reloaded once, the tail
	// cut (journal_repaired=true), the rows intact, and the next save takes
	// the published fast path again.
	wal := journalPath(dir, "main")
	f, err := os.OpenFile(wal, os.O_WRONLY|os.O_APPEND, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.Write([]byte{0, 0, 1, 0, 9, 9, 9}); err != nil {
		t.Fatal(err)
	}
	f.Close()
	mark = len(logs.String())
	if got := reviewRead(t, store, theirID); got != "copied in from another palace" {
		t.Fatalf("after the torn tail, read = %q", got)
	}
	torn := logs.String()[mark:]
	if n := strings.Count(torn, "engine reloaded"); n != 1 || !strings.Contains(torn, "journal_repaired=true") || !strings.Contains(torn, "changed_file=main.gob.wal") {
		t.Fatalf("torn tail: %d reloads, want 1 with journal_repaired=true:\n%s", n, torn)
	}
	t.Logf("torn tail: %s", firstLine(torn, "engine reloaded"))
	mark = len(logs.String())
	after := engineTestSave(t, store, "after-torn", "after", "saved after the repair")
	if got := reviewRead(t, store, after); got != "saved after the repair" || strings.Contains(logs.String()[mark:], "engine_load") {
		t.Fatalf("save after the repair = %q, logs:\n%s", got, logs.String()[mark:])
	}

	// 3. The blind spot: the journal rewritten in place with the same size and
	// its mtime put back. Size, mtime and file index all match the record, so
	// the Store keeps serving what it published; a fresh Store reads the new
	// bytes.
	raw, err := os.ReadFile(wal)
	if err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(wal)
	if err != nil {
		t.Fatal(err)
	}
	swapped := bytes.Replace(raw, []byte("saved after the repair"), []byte("SAVED AFTER THE REPAIR"), 1)
	if bytes.Equal(swapped, raw) {
		t.Fatal("the frame text was not found in the journal")
	}
	swapped = reframeJournal(t, swapped)
	if len(swapped) != len(raw) {
		t.Fatalf("reframed journal changed size %d -> %d", len(raw), len(swapped))
	}
	if err := os.WriteFile(wal, swapped, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(wal, info.ModTime(), info.ModTime()); err != nil {
		t.Fatal(err)
	}
	fresh := reviewStore(t, dir, &otherLogs)
	t.Logf("same-size same-mtime in-place rewrite: open store serves %q, a fresh store reads %q", reviewRead(t, store, after), reviewRead(t, fresh, after))
}

// reframeJournal recomputes each frame's payload checksum after an in-place
// text edit of equal length, so the edited journal is valid.
func reframeJournal(t *testing.T, raw []byte) []byte {
	t.Helper()
	_, pos, err := decodeJournalHeader(raw)
	if err != nil {
		t.Fatal(err)
	}
	out := append([]byte(nil), raw...)
	for pos < len(out) {
		n := int(out[pos])<<24 | int(out[pos+1])<<16 | int(out[pos+2])<<8 | int(out[pos+3])
		payload := out[pos+36 : pos+36+n]
		sum := sha256.Sum256(payload)
		copy(out[pos+36+n:], sum[:])
		pos += 36 + n + 32
	}
	if _, _, _, end, err := parseJournal(out); err != nil || end != len(out) {
		t.Fatalf("reframed journal does not parse: end %d of %d, %v", end, len(out), err)
	}
	return out
}

func firstLine(text, needle string) string {
	for _, line := range strings.Split(text, "\n") {
		if strings.Contains(line, needle) {
			return line
		}
	}
	return ""
}
