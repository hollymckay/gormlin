package jobfiles

// A checked child scan omits a body only for the same nonzero ReadSeq this
// reader validated. These tests hold that bargain on a real filesystem: more
// than the per-kind bound of hot child bodies is validated once and never bought
// again, while a cold snapshot or a full child scan still gets every byte.
// Changed or broken files are read again, never certified, and archived children
// are named without being opened.

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jeffpierce/gormlin/internal/filestore"
)

const checkedChildBodyBytes = 7 << 20 // four of these are over scanKindBytes

// checkedWalk is one visited entry, copied out so assertions outlive the scan.
type checkedWalk struct {
	ID        string
	Archived  bool
	Body      []byte
	Seq       uint64
	Validated bool
	Problem   RetainedProblem
	Err       error
}

// walkChildren runs one child walk: the checked scan when checked is non-nil,
// else the full scan a caller that offers no validation gets.
func walkChildren(t *testing.T, s *Store, checked func(string, uint64) bool) ([]checkedWalk, RetainedScanCounts) {
	t.Helper()
	var got []checkedWalk
	visit := func(entry RetainedEntry) error {
		got = append(got, checkedWalk{ID: entry.ID, Archived: entry.Archived, Body: entry.Job.Body,
			Seq: entry.ReadSeq, Validated: entry.validatedOnly, Problem: entry.Problem, Err: entry.Err})
		return nil
	}
	var counts RetainedScanCounts
	var err error
	if checked == nil {
		_, counts, err = s.ScanRetainedKind(context.Background(), TrackedChildKind, visit)
	} else {
		_, counts, err = s.ScanCheckedChildren(context.Background(), checked, visit)
	}
	if err != nil {
		t.Fatalf("child scan: %v", err)
	}
	return got, counts
}

// nothingChecked is a cold snapshot: it holds no child body, so it proves nothing.
func nothingChecked(string, uint64) bool { return false }

// snapshotChecked is the roster's predicate over the sequences it holds.
func snapshotChecked(seqs map[string]uint64) func(string, uint64) bool {
	return func(id string, seq uint64) bool { return seq != 0 && seqs[id] == seq }
}

func scannedByID(t *testing.T, walked []checkedWalk, want int) map[string]checkedWalk {
	t.Helper()
	if len(walked) != want {
		t.Fatalf("checked walk visited %d entries, want %d", len(walked), want)
	}
	byID := make(map[string]checkedWalk, len(walked))
	for _, entry := range walked {
		if _, dup := byID[entry.ID]; dup {
			t.Fatalf("checked walk visited %s twice", entry.ID)
		}
		byID[entry.ID] = entry
	}
	return byID
}

func wantBody(t *testing.T, entry checkedWalk, child string, body []byte) {
	t.Helper()
	if entry.Body == nil || !sameBody(t, entry.Body, body) {
		t.Fatalf("entry %s did not hand back its whole body (%d bytes)", child, len(entry.Body))
	}
}

func wantKept(t *testing.T, entry checkedWalk, child string, seq uint64) {
	t.Helper()
	if entry.Body != nil || !entry.Validated || entry.Seq != seq {
		t.Fatalf("entry %s: body=%d validated=%v seq=%d, want no body at read %d", child, len(entry.Body), entry.Validated, entry.Seq, seq)
	}
}

func checkedChildBody(id string) []byte {
	return []byte(`{"id":"` + id + `","fill":"` + strings.Repeat("x", checkedChildBodyBytes) + `"}`)
}

// sameBody compares what the scan handed out with what was written, ignoring only
// envelope whitespace: a body that is not these bytes is not the body.
func sameBody(t *testing.T, got, want []byte) bool {
	t.Helper()
	if bytes.Equal(got, want) {
		return true
	}
	compact := func(raw []byte) []byte {
		var out bytes.Buffer
		if err := json.Compact(&out, raw); err != nil {
			t.Fatalf("body is not JSON: %v", err)
		}
		return out.Bytes()
	}
	return bytes.Equal(compact(got), compact(want))
}

func TestCheckedChildScanValidatesBodiesOnceAndFullScansStillSeeThem(t *testing.T) {
	files, err := filestore.New(t.TempDir(), nil)
	if err != nil {
		t.Fatal(err)
	}
	s := New(files, nil)
	children := []string{"chk-0", "chk-1", "chk-2", "chk-3"}
	bodies := make(map[string][]byte, len(children))
	total := 0
	for _, child := range children {
		bodies[child] = checkedChildBody(child)
		total += len(bodies[child])
		if err := s.Write(Job{ID: child, Kind: TrackedChildKind, State: StateDone, Title: "checked " + child, Body: bodies[child]}); err != nil {
			t.Fatalf("write child %s: %v", child, err)
		}
	}
	if total <= scanKindBytes {
		t.Fatalf("hot child bodies total %d bytes, not over the %d-byte per-kind bound that used to bound them", total, scanKindBytes)
	}

	// A cold walk reads every child whole and publishes what it validated.
	first, counts := walkChildren(t, s, nothingChecked)
	if counts.Listed != len(children) || counts.Read != len(children) || counts.Kept != 0 {
		t.Fatalf("cold checked walk: listed=%d read=%d kept=%d, want %d/%d/0", counts.Listed, counts.Read, counts.Kept, len(children), len(children))
	}
	seqs := make(map[string]uint64, len(children))
	for child, entry := range scannedByID(t, first, len(children)) {
		if entry.Archived || !entry.Validated || entry.Seq == 0 {
			t.Fatalf("cold read of %s: archived=%v validated=%v seq=%d, want a published validation", child, entry.Archived, entry.Validated, entry.Seq)
		}
		wantBody(t, entry, child, bodies[child])
		seqs[child] = entry.Seq
	}
	s.mu.Lock()
	entries, keptBytes := s.scanCacheSizeLocked()
	checkedBytes := s.scannedCheckedBytes
	s.mu.Unlock()
	if entries != len(children) || checkedBytes != keptBytes || keptBytes <= 0 || keptBytes > scanCheckedReserve {
		t.Fatalf("kept %d entries charging %d bytes (%d checked), want %d inside the %d-byte reservation",
			entries, keptBytes, checkedBytes, len(children), scanCheckedReserve)
	}
	if keptBytes*4 > int64(total) {
		t.Fatalf("the walk charges %d bytes for %d bytes of child bodies: it kept bodies, not their envelopes", keptBytes, total)
	}

	// Two cold walks (two parent scopes holding nothing) still agree on the read
	// each child was validated under: a cold walk cannot publish another one.
	overlap, counts := walkChildren(t, s, nothingChecked)
	if counts.Read != len(children) || counts.Kept != 0 {
		t.Fatalf("second cold checked walk: read=%d kept=%d, want %d/0", counts.Read, counts.Kept, len(children))
	}
	for child, entry := range scannedByID(t, overlap, len(children)) {
		if entry.Seq != seqs[child] {
			t.Fatalf("second cold walk of %s reported read %d, want the validated %d", child, entry.Seq, seqs[child])
		}
		wantBody(t, entry, child, bodies[child])
	}

	warm, counts := walkChildren(t, s, snapshotChecked(seqs))
	if counts.Read != 0 || counts.Kept != len(children) {
		t.Fatalf("warm checked walk: read=%d kept=%d, want 0/%d", counts.Read, counts.Kept, len(children))
	}
	for child, entry := range scannedByID(t, warm, len(children)) {
		wantKept(t, entry, child, seqs[child])
	}

	// A caller with no validation gets every body, and the copy is its own: the
	// full scan does not answer from a validation entry, and scribbling on what
	// it hands out reaches neither the scan cache nor the file.
	full, counts := walkChildren(t, s, nil)
	if counts.Read != len(children) || counts.Kept != 0 {
		t.Fatalf("full child scan: read=%d kept=%d, want %d/0: no validation must mean every body is read", counts.Read, counts.Kept, len(children))
	}
	for child, entry := range scannedByID(t, full, len(children)) {
		if entry.Validated || entry.Seq != 0 {
			t.Fatalf("full scan of %s answered as validated (seq=%d)", child, entry.Seq)
		}
		wantBody(t, entry, child, bodies[child])
		entry.Body[0] = 'Z'
	}
	if _, counts := walkChildren(t, s, snapshotChecked(seqs)); counts.Read != 0 || counts.Kept != len(children) {
		t.Fatalf("checked walk after a full scan: read=%d kept=%d, want 0/%d: the full scan dropped the validation entries", counts.Read, counts.Kept, len(children))
	}
	reread, counts := walkChildren(t, s, nil)
	if counts.Read != len(children) {
		t.Fatalf("second full child scan read %d, want %d", counts.Read, len(children))
	}
	for child, entry := range scannedByID(t, reread, len(children)) {
		wantBody(t, entry, child, bodies[child])
	}

	// A store rewrite changes identity and validation: that child is read again.
	rewritten := []byte(`{"id":"chk-0","fill":"rewritten"}`)
	if err := s.Write(Job{ID: "chk-0", Kind: TrackedChildKind, State: StateDone, Title: "rewritten child", Body: rewritten}); err != nil {
		t.Fatalf("rewrite child chk-0: %v", err)
	}
	afterRewrite, counts := walkChildren(t, s, snapshotChecked(seqs))
	if counts.Read != 1 || counts.Kept != len(children)-1 {
		t.Fatalf("checked walk after a rewrite: read=%d kept=%d, want 1/%d", counts.Read, counts.Kept, len(children)-1)
	}
	for child, entry := range scannedByID(t, afterRewrite, len(children)) {
		if child == "chk-0" {
			wantBody(t, entry, child, rewritten)
			if entry.Seq == 0 || entry.Seq == seqs[child] {
				t.Fatalf("rewritten child kept read %d, want a new validation", entry.Seq)
			}
			seqs[child] = entry.Seq
			continue
		}
		wantKept(t, entry, child, seqs[child])
	}

	// An external write of a different size with a broken body is a problem a
	// checked walk reports, instead of certifying the bytes it once validated.
	damaged := "chk-1"
	damagedPath, err := files.Path(EnvelopePath(TrackedChildKind, damaged, false))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(damagedPath, []byte(`{"id":"chk-1","broken`), 0o644); err != nil {
		t.Fatalf("damage child %s outside the store: %v", damaged, err)
	}
	brokenWalk, counts := walkChildren(t, s, snapshotChecked(seqs))
	if counts.Read != 1 || counts.Kept != len(children)-1 {
		t.Fatalf("checked walk over a damaged child: read=%d kept=%d, want 1/%d", counts.Read, counts.Kept, len(children)-1)
	}
	broken := scannedByID(t, brokenWalk, len(children))
	entry, ok := broken[damaged]
	if !ok || entry.Problem != RetainedUnreadable || entry.Err == nil || entry.Body != nil {
		t.Fatalf("damaged child: visited=%v problem=%q err=%v body=%d, want a reported unreadable entry", ok, entry.Problem, entry.Err, len(entry.Body))
	}
	for child, other := range broken {
		if child != damaged {
			wantKept(t, other, child, seqs[child])
		}
	}
	if _, counts := walkChildren(t, s, snapshotChecked(seqs)); counts.Read != 1 {
		t.Fatalf("second walk over the damage read %d files, want 1: a validation problem was kept", counts.Read)
	}

	// Archived children are named and never opened: one store-archived child, and
	// one active id whose archived copy is garbage. Neither may be decoded, and the
	// ambiguous id is reported from the listing instead of from either file.
	archived, ambiguous := "chk-3", "chk-2"
	if err := s.Archive(archived); err != nil {
		t.Fatalf("archive child %s: %v", archived, err)
	}
	copied, err := files.Path(EnvelopePath(TrackedChildKind, ambiguous, true))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(copied), 0o755); err != nil {
		t.Fatalf("make archive folder: %v", err)
	}
	if err := os.WriteFile(copied, []byte(`{not a job envelope`), 0o644); err != nil {
		t.Fatalf("put garbage in the archive for %s: %v", ambiguous, err)
	}
	archiveWalk, counts := walkChildren(t, s, snapshotChecked(seqs))
	if counts.ArchivedSkipped != 2 {
		t.Fatalf("checked walk named %d archived envelopes, want the two it did not open", counts.ArchivedSkipped)
	}
	if counts.Read != 2 {
		t.Fatalf("checked walk read %d files, want 2 (the damaged child and the ambiguous listing answer): an archived child was opened", counts.Read)
	}
	if counts.Listed != len(children)-1 || counts.Kept != len(children)-3 {
		t.Fatalf("checked walk with archived children: listed=%d kept=%d, want %d/%d", counts.Listed, counts.Kept, len(children)-1, len(children)-3)
	}
	byID := scannedByID(t, archiveWalk, len(children)-1)
	entry, ok = byID[ambiguous]
	if !ok || entry.Archived || entry.Problem != RetainedAmbiguous || entry.Err == nil || entry.Body != nil || entry.Seq != 0 {
		t.Fatalf("ambiguous child: visited=%v archived=%v problem=%q err=%v body=%d seq=%d, want an ambiguity that certifies nothing",
			ok, entry.Archived, entry.Problem, entry.Err, len(entry.Body), entry.Seq)
	}
	if _, visited := byID[archived]; visited {
		t.Fatalf("checked walk visited archived child %s", archived)
	}
	for child, other := range byID {
		if other.Archived {
			t.Fatalf("checked walk visited %s from the archive", child)
		}
	}
}
