package jobfiles

import (
	"bytes"
	"encoding/json"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jeffpierce/gormlin/internal/filestore"
)

// testSnapshotBody is one child's captured output: large and repetitive the way
// real child output is, so the packed form is genuinely smaller.
func testSnapshotBody(size int, tag string) json.RawMessage {
	line := "captured result line for " + tag + "; "
	return json.RawMessage(`{"tag":"` + tag + `","output":"` + strings.Repeat(line, size/len(line)+1) + `"}`)
}

func testSnapshotStore(t *testing.T) *Store {
	t.Helper()
	files, err := filestore.New(t.TempDir(), nil)
	if err != nil {
		t.Fatal(err)
	}
	return New(files, nil)
}

func testSnapshotClock() time.Time {
	return time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)
}

func testWriteJob(t *testing.T, s *Store, job Job) {
	t.Helper()
	if err := s.Write(job); err != nil {
		t.Fatal(err)
	}
}

func testReadJob(t *testing.T, s *Store, id string) Job {
	t.Helper()
	job, err := s.Read(id)
	if err != nil {
		t.Fatal(err)
	}
	return job
}

func testSnapshotIDs(snaps []*JobSnapshot) []string {
	ids := make([]string, 0, len(snaps))
	for _, snap := range snaps {
		ids = append(ids, snap.job.ID)
	}
	return ids
}

// testSingleChildSnapshot lists the child kind, which builds its index, and
// insists the one entry comes back.
func testSingleChildSnapshot(t *testing.T, s *Store) *JobSnapshot {
	t.Helper()
	snaps, err := s.ListSnapshots(TrackedChildKind)
	if err != nil || len(snaps) != 1 {
		t.Fatalf("ListSnapshots: %d snapshots, err %v", len(snaps), err)
	}
	return snaps[0]
}

// A frozen child body comes back byte for byte from packed storage and from a
// raw one, and no caller reaches the bytes a snapshot itself holds.
func TestFreezeJobPacksAChildBodyLosslessly(t *testing.T) {
	body := testSnapshotBody(30<<10, "packed")
	snap := freezeJob(Job{ID: "child-packed", Kind: TrackedChildKind, State: StateDone,
		CreatedAt: testSnapshotClock(), Body: body})
	if snap.packed == nil || snap.job.Body != nil {
		t.Fatal("a 30 KiB tracked child body was not packed away at the initial build")
	}
	got := snap.Job()
	if got.ID != "child-packed" || got.Kind != TrackedChildKind || !got.CreatedAt.Equal(testSnapshotClock()) {
		t.Fatalf("the packed snapshot changed the envelope: %+v", got)
	}
	if !bytes.Equal(got.Body, body) {
		t.Fatalf("the packed child body did not survive: %d bytes, want %d", len(got.Body), len(body))
	}
	got.Body[0] = 'x'
	if !bytes.Equal(snap.Job().Body, body) {
		t.Fatal("a caller's edit reached the packed snapshot")
	}
	// A command body keeps its raw bytes and costs no codec work; a small child
	// body stays below the packing floor.
	commandBody := testSnapshotBody(30<<10, "command")
	command := freezeJob(Job{ID: "cmd-raw", Kind: "command", State: StateDone, Body: commandBody})
	if command.packed != nil {
		t.Fatal("a command body was packed")
	}
	detached := command.Job()
	if !bytes.Equal(detached.Body, commandBody) {
		t.Fatal("a raw snapshot did not return its body")
	}
	detached.Body[0] = 'x'
	if command.job.Body[0] == 'x' {
		t.Fatal("a raw snapshot handed out its own body bytes")
	}
	small := freezeJob(Job{ID: "child-small", Kind: TrackedChildKind, State: StateDone, Body: json.RawMessage(`{"ok":true}`)})
	if small.packed != nil {
		t.Fatal("a child body below the floor was packed")
	}
}

// One published snapshot serves every reader, and each reader gets bytes of its
// own: no decode is shared, so no caller can reach another's copy.
func TestAPackedSnapshotServesEveryDetachedReader(t *testing.T) {
	s := testSnapshotStore(t)
	job := Job{ID: "child-shared", Kind: TrackedChildKind, State: StateDone, Title: "shared",
		CreatedAt: testSnapshotClock(), Body: testSnapshotBody(30<<10, "shared")}
	testWriteJob(t, s, job)
	disk := testReadJob(t, s, job.ID)
	snap := testSingleChildSnapshot(t, s)
	if snap.packed == nil {
		t.Fatal("the index kept the listed child body raw instead of packing it")
	}
	if again, err := s.ListSnapshots(TrackedChildKind); err != nil || len(again) != 1 || again[0] != snap {
		t.Fatalf("a second listing did not hand back the same published snapshot: %v", err)
	}
	bodies := make([][]byte, 4)
	var wg sync.WaitGroup
	for i := range bodies {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			bodies[i] = snap.Job().Body
		}(i)
	}
	wg.Wait()
	for i, body := range bodies {
		if !bytes.Equal(body, disk.Body) {
			t.Fatalf("reader %d got %d bytes, want the %d bytes on disk", i, len(body), len(disk.Body))
		}
	}
	bodies[0][0] = 'x'
	if !bytes.Equal(bodies[1], disk.Body) || !bytes.Equal(snap.Job().Body, disk.Body) {
		t.Fatal("one reader's edit reached another reader or the snapshot")
	}
}

// A replaced or deleted entry keeps serving readers that already hold it, and
// its body shares no bytes with what replaced it.
func TestAnOldSnapshotSurvivesReplacementAndRemoval(t *testing.T) {
	s := testSnapshotStore(t)
	first := Job{ID: "child-versioned", Kind: TrackedChildKind, State: StateDone, Title: "first",
		CreatedAt: testSnapshotClock(), Body: testSnapshotBody(30<<10, "first")}
	testWriteJob(t, s, first)
	disk := testReadJob(t, s, first.ID)
	old := testSingleChildSnapshot(t, s)
	if old.packed == nil {
		t.Fatal("the index did not pack the first child body")
	}
	replacement := testSnapshotBody(30<<10, "second")
	testWriteJob(t, s, Job{ID: first.ID, Kind: TrackedChildKind, State: StateDone, Title: "second",
		CreatedAt: first.CreatedAt, Body: replacement})
	current := testSingleChildSnapshot(t, s)
	if current == old {
		t.Fatal("the replacement did not publish a new snapshot")
	}
	if !bytes.Equal(current.Job().Body, replacement) {
		t.Fatal("the replacement's body did not reach the listing")
	}
	kept := old.Job().Body
	if !bytes.Equal(kept, disk.Body) {
		t.Fatalf("the replaced snapshot's body changed: %d bytes, want %d", len(kept), len(disk.Body))
	}
	kept[0] = 'x'
	if !bytes.Equal(old.Job().Body, disk.Body) || !bytes.Equal(current.Job().Body, replacement) {
		t.Fatal("an old snapshot's returned bytes reached the live index")
	}
	if err := s.Delete(first.ID, "test snapshot removal"); err != nil {
		t.Fatal(err)
	}
	if snaps, err := s.ListSnapshots(TrackedChildKind); err != nil || len(snaps) != 0 {
		t.Fatalf("ListSnapshots after removal: %d snapshots, err %v", len(snaps), err)
	}
	if !bytes.Equal(old.Job().Body, disk.Body) {
		t.Fatal("a deleted entry's old snapshot stopped serving its body")
	}
}

// Rewriting a packed child with the same envelope in compact form is not a
// write: no stamp, no change notice, and the published snapshot stays.
func TestACompactRewriteOfAPackedChildIsNotAWrite(t *testing.T) {
	s := testSnapshotStore(t)
	job := Job{ID: "child-rewritten", Kind: TrackedChildKind, State: StateDone, Title: "rewritten",
		CreatedAt: testSnapshotClock(), Body: testSnapshotBody(30<<10, "rewritten")}
	testWriteJob(t, s, job)
	published := testSingleChildSnapshot(t, s)
	if published.packed == nil {
		t.Fatal("ListSnapshots did not pack the child body")
	}
	disk := testReadJob(t, s, job.ID)
	var compact bytes.Buffer
	if err := json.Compact(&compact, disk.Body); err != nil {
		t.Fatal(err)
	}
	rewrite := disk
	rewrite.Body = compact.Bytes()
	var changes int
	stop := s.ObserveChanges(func(string) { changes++ })
	defer stop()
	var notify func()
	var report WriteReport
	if err := s.WriteDeferredReport(rewrite, &notify, &report); err != nil {
		t.Fatal(err)
	}
	if report.Committed {
		t.Fatal("a rewrite of the same envelope committed a file write")
	}
	if notify != nil {
		t.Fatal("a skipped write asked for a change notice")
	}
	if changes != 0 {
		t.Fatalf("%d change notices for a rewrite that changed nothing", changes)
	}
	after := testReadJob(t, s, job.ID)
	if !after.UpdatedAt.Equal(disk.UpdatedAt) {
		t.Fatalf("the skipped write moved UpdatedAt from %v to %v", disk.UpdatedAt, after.UpdatedAt)
	}
	if snaps := testSingleChildSnapshot(t, s); snaps != published {
		t.Fatal("the skipped write replaced the published snapshot")
	}
}

// An interrupted child stays unfinished through the index: ListUnfinished must
// still return it, whole, before and after the index answers.
func TestListUnfinishedKeepsAnInterruptedChild(t *testing.T) {
	s := testSnapshotStore(t)
	base := testSnapshotClock()
	interrupted := Job{ID: "child-interrupted", Kind: TrackedChildKind, State: StateInterrupted,
		Cause: "Gormlin stopped while the child was running", CreatedAt: base,
		Body: testSnapshotBody(30<<10, "interrupted")}
	finished := Job{ID: "child-finished", Kind: TrackedChildKind, State: StateDone,
		CreatedAt: base.Add(time.Second), Body: testSnapshotBody(30<<10, "finished")}
	for _, job := range []Job{interrupted, finished} {
		if err := s.Write(job); err != nil {
			t.Fatal(err)
		}
	}
	disk := testReadJob(t, s, interrupted.ID)
	for call := 1; call <= 2; call++ { // the second call answers from the built index
		unfinished, err := s.ListUnfinished(TrackedChildKind)
		if err != nil {
			t.Fatal(err)
		}
		if len(unfinished) != 1 || unfinished[0].ID != interrupted.ID || unfinished[0].State != StateInterrupted {
			t.Fatalf("call %d: ListUnfinished = %+v, want only the interrupted child", call, unfinished)
		}
		if !bytes.Equal(unfinished[0].Body, disk.Body) {
			t.Fatalf("call %d: the interrupted body changed: %d bytes, want %d", call, len(unfinished[0].Body), len(disk.Body))
		}
	}
}

// A write and a removal that land while a kind is being built are carried in
// the build's overlay: the swap publishes the stored (raw) snapshot and drops
// the removed id, so the index is what the writer left, not what the folder
// held when the build began.
func TestTheIndexBuildOverlayCarriesAWriteAndARemoval(t *testing.T) {
	s := testSnapshotStore(t)
	base := testSnapshotClock()
	kept := Job{ID: "child-kept", Kind: TrackedChildKind, State: StateDone,
		CreatedAt: base, Body: json.RawMessage(`{"tag":"kept"}`)}
	removed := Job{ID: "child-removed", Kind: TrackedChildKind, State: StateDone,
		CreatedAt: base.Add(time.Second), Body: json.RawMessage(`{"tag":"removed"}`)}
	for _, job := range []Job{kept, removed} {
		if err := s.Write(job); err != nil {
			t.Fatal(err)
		}
	}
	added := &JobSnapshot{job: Job{ID: "child-added", Kind: TrackedChildKind, State: StateDone,
		Title: "written during the build", CreatedAt: base.Add(2 * time.Second), Body: json.RawMessage(`{"tag":"added"}`)}}
	build := &indexBuild{kind: TrackedChildKind, done: make(chan struct{}), trigger: "test_overlay"}
	build.overlay = map[string]*JobSnapshot{added.job.ID: added, removed.ID: nil}
	s.mu.Lock()
	if s.builds == nil {
		s.builds = make(map[string]*indexBuild)
	}
	s.builds[TrackedChildKind] = build
	s.mu.Unlock()
	if err := s.runBuild(build); err != nil {
		t.Fatal(err)
	}
	snaps, err := s.ListSnapshots(TrackedChildKind)
	if err != nil {
		t.Fatal(err)
	}
	if ids := testSnapshotIDs(snaps); len(ids) != 2 || ids[0] != kept.ID || ids[1] != added.job.ID {
		t.Fatalf("listing after the swap = %v, want [%s %s]", ids, kept.ID, added.job.ID)
	}
	if snaps[1] != added {
		t.Fatal("the swap froze a new snapshot instead of publishing the one the write stored")
	}
}
