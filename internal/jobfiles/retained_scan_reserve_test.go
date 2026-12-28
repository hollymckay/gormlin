package jobfiles

import (
	"fmt"
	"io/fs"
	"testing"
	"time"
)

type reserveInfo struct {
	size int64
	mod  time.Time
}

func (i reserveInfo) Name() string       { return "x.json" }
func (i reserveInfo) Size() int64        { return i.size }
func (i reserveInfo) Mode() fs.FileMode  { return 0o644 }
func (i reserveInfo) ModTime() time.Time { return i.mod }
func (i reserveInfo) IsDir() bool        { return false }
func (i reserveInfo) Sys() any           { return nil }

func reserveChild(id string, body int) RetainedEntry {
	return RetainedEntry{ID: id, Job: Job{ID: id, Kind: TrackedChildKind, State: "done", Body: make([]byte, body)}}
}

// TestChildValidationReserveInsideKindBound proves the 4 MiB validation reserve is inside the child kind's 24 MiB
// bound: archived child bodies fill at most 20 MiB of it, a checking walk's entry still fits afterwards, and a
// full read of the same hot child neither replaces it nor is damage to it ever kept over it.
func TestChildValidationReserveInsideKindBound(t *testing.T) {
	root := &rootAuthority{}
	info := reserveInfo{size: 1 << 20, mod: time.Unix(1_700_000_000, 0)}
	archived := KindArchiveFolder(TrackedChildKind)
	kept := 0
	for i := 0; i < 40; i++ {
		entry := reserveChild(fmt.Sprintf("old-%d", i), 1<<20)
		if root.keepScanLocked(archived, entry.ID, info, &entry, false) && entry.ReadSeq != 0 {
			kept++
		}
	}
	if used := root.scannedKindBytes[TrackedChildKind]; used > scanKindBytes-scanCheckedReserve || kept == 0 {
		t.Fatalf("archived child bodies kept %d entries charging %d bytes, want some and at most %d", kept, used, scanKindBytes-scanCheckedReserve)
	}

	hot := KindFolder(TrackedChildKind)
	entry := reserveChild("hot-1", 1<<20)
	if !root.keepScanLocked(hot, entry.ID, info, &entry, true) || !entry.validatedOnly || entry.ReadSeq == 0 {
		t.Fatalf("checking read after the archive filled: validatedOnly=%v ReadSeq=%d, want a validation entry", entry.validatedOnly, entry.ReadSeq)
	}
	seq := entry.ReadSeq
	if root.scannedCheckedBytes <= 0 || root.scannedKindBytes[TrackedChildKind] > scanKindBytes {
		t.Fatalf("checked bytes %d, child kind bytes %d: want a charged reserve inside the kind bound", root.scannedCheckedBytes, root.scannedKindBytes[TrackedChildKind])
	}

	full := reserveChild("hot-1", 1<<20)
	if root.keepScanLocked(hot, full.ID, info, &full, false) || full.ReadSeq != 0 {
		t.Fatalf("a full read of a hot child was kept: ReadSeq=%d, want it handed on unkept", full.ReadSeq)
	}
	bad := RetainedEntry{ID: "hot-1", Problem: RetainedUnreadable}
	if !root.keepScanLocked(hot, bad.ID, info, &bad, false) {
		t.Fatal("a damaged read of unchanged bytes reported not kept")
	}
	if got := root.scanned[scanKey(hot, "hot-1")]; !got.entry.validatedOnly || got.entry.ReadSeq != seq {
		t.Fatalf("validation entry after a full read and a damaged read: validatedOnly=%v ReadSeq=%d, want it kept with %d", got.entry.validatedOnly, got.entry.ReadSeq, seq)
	}

	again := reserveChild("hot-1", 1<<20)
	if !root.keepScanLocked(hot, again.ID, info, &again, true) || again.ReadSeq != seq {
		t.Fatalf("a second checking read of the same bytes got ReadSeq=%d, want the published %d", again.ReadSeq, seq)
	}
}
