package review

import (
	"context"
	"encoding/json"
	"fmt"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/jeffpierce/gormlin/internal/jobfiles"
	"github.com/jeffpierce/gormlin/internal/seam"
)

// largeReview writes one run's review file shaped like the ones that filled
// the app's memory: 3,880 files of about 90 diff rows each.
func largeReview(t *testing.T) *jobfiles.Store {
	t.Helper()
	snap := Snapshot{Repository: "/repo"}
	line := strings.Repeat("x", 44)
	for i := range 3880 {
		change := fileChange(fmt.Sprintf("folder/file%04d.go", i), strings.Repeat(line+"\n", 45), strings.Repeat(line+"\n", 25))
		change.Diff.Lines = nil
		for n := range 88 {
			change.Diff.Lines = append(change.Diff.Lines, DiffLine{Kind: "context", Text: line, OldLine: &n, NewLine: &n})
		}
		snap.Files = append(snap.Files, change)
	}
	snap.Files[0].Diff = FileDiff{Path: snap.Files[0].Path, Binary: true}
	raw, err := json.Marshal(snap)
	if err != nil {
		t.Fatal(err)
	}
	snap.Digest = digest(raw)
	store := fileRowStore(t, Proposal{ID: "prop1", RunID: "run1", State: "proposed", Revision: 1, Snapshot: snap})
	if err := store.book.with(func() error { return nil }); err != nil {
		t.Fatal(err)
	}
	return store.book.jobs
}

func liveHeap() int64 {
	runtime.GC()
	runtime.GC()
	var m runtime.MemStats
	runtime.ReadMemStats(&m)
	return int64(m.HeapAlloc)
}

// A run's file contents and diff rows stay in its review file: a loaded book
// holds a small part of it, and a change to the run keeps every byte
// (gormlin_bugs:803).
func TestBookLeavesFileContentsInTheReviewFile(t *testing.T) {
	jobs, ctx, endpoint := largeReview(t), context.Background(), seam.SurfaceEndpoint{}
	before := liveHeap()
	store := &Store{book: newBook(jobs, quiet()), log: quiet()}
	if err := store.book.with(func() error { return store.book.ensureRun("run1") }); err != nil {
		t.Fatal(err)
	}
	size := store.book.stats.bytes
	loaded := liveHeap() - before

	list, err := store.Query(ctx, endpoint, seam.ReviewQuery{Action: "list"})
	if err != nil || len(list.Proposals) != 1 || list.Proposals[0].Files[0].Size != 25*45 {
		t.Fatalf("list lost the size of a binary file: %v", err)
	}
	started := time.Now()
	if err := store.book.admit(func() error {
		row, e := store.book.proposal("prop1", "")
		if e == nil {
			store.book.move(row, "rejected")
		}
		return e
	}); err != nil {
		t.Fatal(err)
	}
	wrote := time.Since(started)
	started = time.Now()
	whole, err := store.Read(ctx, endpoint, "prop1")
	if err != nil {
		t.Fatal(err)
	}
	read := time.Since(started)
	if err := whole.Snapshot.Verify(); err != nil || whole.State != "rejected" || whole.Revision != 2 {
		t.Fatalf("after a change the record is %s revision %d: %v", whole.State, whole.Revision, err)
	}
	whole = Proposal{}
	after := liveHeap() - before
	t.Logf("review file %d KB; heap held after load %d KB, after a change and a read %d KB; change %s, read %s",
		size>>10, loaded>>10, after>>10, wrote.Round(time.Millisecond), read.Round(time.Millisecond))
	if max(loaded, after) > size/10 {
		t.Errorf("the book holds %d KB of a %d KB review file", max(loaded, after)>>10, size>>10)
	}
	runtime.KeepAlive(store)
}
