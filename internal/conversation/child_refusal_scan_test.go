package conversation

import (
	"context"
	"encoding/json"
	"os"
	"slices"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/jeffpierce/gormlin/internal/jobfiles"
	"github.com/jeffpierce/gormlin/internal/seam"
)

// The child capture failure read used to be one strict list of every child job, bodies and all (host-3410-R); it now
// walks the child kind once and keeps only what it needs to answer. What the list answered is the contract the walk
// must keep: which child's copy of a refusal wins, in what order rows come back, and that evidence it cannot trust is
// refused in the same words instead of reading as absence. These tests pin all three against the retained list it
// replaced, through real homes: an active folder and an archive month folder.

func TestRetainedRefusalsReadBothHomesLikeTheRetainedList(t *testing.T) {
	_, h := openTestHomes(t)
	s := NewStore(h, nil)
	jobs := s.homes.Jobs
	// A fixed clock keeps the ordering keys unambiguous; the fixture is about order, not about time.
	base := time.Date(2026, 12, 27, 18, 0, 0, 0, time.UTC)
	refusal := func(id string, sequence int64, child string) seam.ChildResultCaptureRefusal {
		return seam.ChildResultCaptureRefusal{SchemaVersion: seam.ChildResultCaptureRefusalSchema, RefusalID: seam.OpaqueID(id),
			Sequence: sequence, ChildWorkOriginID: seam.OpaqueID(child), CreatedAt: base.Add(time.Duration(sequence) * time.Second)}
	}
	child := func(id string, createdAt time.Time, rows ...seam.ChildResultCaptureRefusal) {
		t.Helper()
		writeChildEnvelope(t, jobs, id, createdAt, refusalBody(t, rows...))
	}
	archive := func(id string) {
		t.Helper()
		if err := jobs.Archive(id); err != nil {
			t.Fatalf("archive the fixture child job %s: %v", id, err)
		}
		if _, err := os.Stat(childHotPath(t, s, id)); !os.IsNotExist(err) {
			t.Fatalf("the fixture child job %s stayed in the active folder (%v); the archived placement is not under test", id, err)
		}
	}
	// child-d is the oldest job and is archived: its row comes first in sequence order.
	child("child-d", base, refusal("refusal-first", 3, "child-d"))
	archive("child-d")
	// child-b is archived and older than every active child. The active folder is listed first, but the list's order
	// (creation time, then id) gives the shared refusal to child-b, not to child-a's later row.
	child("child-b", base.Add(time.Hour), refusal("refusal-shared", 2, "child-b"), refusal("refusal-archived", 8, "child-b"))
	archive("child-b")
	// child-a and child-c were created together, so the id breaks the tie: child-a's copy of refusal-tie wins.
	child("child-a", base.Add(2*time.Hour), refusal("refusal-shared", 5, "child-a"), refusal("refusal-tie", 6, "child-a"))
	child("child-c", base.Add(2*time.Hour), refusal("refusal-tie", 1, "child-c"))
	child("child-e", base.Add(3*time.Hour), refusal("refusal-last", 12, "child-e"))
	// A child with no refusal rows contributes nothing.
	child("child-f", base.Add(4*time.Hour))
	// A body that is not a child record is passed over with a warning, never read as a failure.
	writeChildEnvelope(t, jobs, "child-g", base.Add(5*time.Hour), json.RawMessage(`"not a child record"`))

	want := []refusalRow{
		{refusal: "refusal-shared", sequence: 2, child: "child-b"},
		{refusal: "refusal-first", sequence: 3, child: "child-d"},
		{refusal: "refusal-tie", sequence: 6, child: "child-a"},
		{refusal: "refusal-archived", sequence: 8, child: "child-b"},
		{refusal: "refusal-last", sequence: 12, child: "child-e"},
	}
	got, err := s.retainedRefusals(context.Background())
	if err != nil {
		t.Fatalf("read child capture failures across both homes: %v", err)
	}
	if rows := refusalRows(got); !slices.Equal(rows, want) {
		t.Fatalf("child capture failures = %v, want %v (the earliest child's copy of a shared refusal wins, then the sequence orders the result)", rows, want)
	}
	if rows := refusalRows(refusalsFromRetainedList(t, s)); !slices.Equal(rows, want) {
		t.Fatalf("the retained list the streaming read replaced answers %v, want %v: the two reads disagree", rows, want)
	}
}

func TestRetainedRefusalsRefuseChildEvidenceItCannotTrust(t *testing.T) {
	t.Run("a damaged envelope", func(t *testing.T) {
		_, h := openTestHomes(t)
		s := NewStore(h, nil)
		writeChildEnvelope(t, s.homes.Jobs, "child-damaged", time.Now().UTC(), refusalBody(t, fixtureRefusal("refusal-1", 1)))
		// An interrupted write (or a hand edit) leaves an envelope that cannot be decoded. It must not read as a child
		// with no failures.
		damaged := `{"id":"child-damaged","kind":"child","state":"done","body":`
		if err := os.WriteFile(childHotPath(t, s, "child-damaged"), []byte(damaged), 0o600); err != nil {
			t.Fatalf("damage the fixture child envelope: %v", err)
		}
		expectRetainedRefusalError(t, s, "jobfiles: retained envelope child-damaged is unreadable: retained job cannot be read: decode jobs/child/child-damaged.json")
	})

	t.Run("the same child in both homes", func(t *testing.T) {
		_, h := openTestHomes(t)
		s := NewStore(h, nil)
		body := refusalBody(t, fixtureRefusal("refusal-1", 1))
		writeChildEnvelope(t, s.homes.Jobs, "child-dup", time.Now().UTC(), body)
		if err := s.homes.Jobs.Archive("child-dup"); err != nil {
			t.Fatalf("archive the fixture child job child-dup: %v", err)
		}
		// A restore that stopped after copying the envelope back leaves a second copy in the active folder; the read
		// must refuse both of them, never pick one.
		envelope, err := json.Marshal(jobfiles.Job{ID: "child-dup", Kind: childJobKind, State: jobfiles.StateDone, Body: body})
		if err != nil {
			t.Fatalf("encode the second copy of child-dup: %v", err)
		}
		if err := os.WriteFile(childHotPath(t, s, "child-dup"), envelope, 0o600); err != nil {
			t.Fatalf("place the second copy of child-dup: %v", err)
		}
		expectRetainedRefusalError(t, s, "jobfiles: retained envelope child-dup is ambiguous_placement: retained job exists in both homes")
	})

	t.Run("a file name that is not a job id", func(t *testing.T) {
		_, h := openTestHomes(t)
		s := NewStore(h, nil)
		writeChildEnvelope(t, s.homes.Jobs, "child-ok", time.Now().UTC(), refusalBody(t))
		// The strict reads name a file with no usable id as "(invalid file name)".
		path, err := s.homes.Files.Path(jobfiles.KindFolder(childJobKind) + "/not a job id.json")
		if err != nil {
			t.Fatalf("name the invalid fixture file: %v", err)
		}
		if err := os.WriteFile(path, []byte(`{}`), 0o600); err != nil {
			t.Fatalf("place the invalid fixture file: %v", err)
		}
		expectRetainedRefusalError(t, s, "jobfiles: retained envelope (invalid file name) is invalid_identity")
	})
}

// refusalRow is what a test compares about one refusal: identity, order and the child whose copy won.
type refusalRow struct {
	refusal  seam.OpaqueID
	sequence int64
	child    seam.OpaqueID
}

func refusalRows(refusals []seam.ChildResultCaptureRefusal) []refusalRow {
	rows := make([]refusalRow, 0, len(refusals))
	for _, refusal := range refusals {
		rows = append(rows, refusalRow{refusal: refusal.RefusalID, sequence: refusal.Sequence, child: refusal.ChildWorkOriginID})
	}
	return rows
}

// expectRetainedRefusalError asserts that the streaming read refuses rather than reporting a partial or empty
// answer, and that it refuses in exactly the words the strict retained list it replaced uses.
func expectRetainedRefusalError(t *testing.T, s *Store, want string) {
	t.Helper()
	rows, err := s.retainedRefusals(context.Background())
	if err == nil {
		t.Fatalf("child evidence that cannot be trusted read as absence: %v", refusalRows(rows))
	}
	if len(rows) != 0 {
		t.Fatalf("a refused read returned rows: %v", refusalRows(rows))
	}
	_, listErr := s.homes.Jobs.ListRetainedStrict(childJobKind)
	if listErr == nil || "read retained child capture failures: "+listErr.Error() != err.Error() {
		t.Fatalf("the streaming read refused with %q; the retained list it replaced says %v", err.Error(), listErr)
	}
	if !strings.Contains(err.Error(), want) {
		t.Fatalf("the refusal does not name the evidence as the retained list does: %q, want it to contain %q", err.Error(), want)
	}
}

// refusalsFromRetainedList is retainedRefusals as one strict retained list answered it (child_refusal_storage.go
// before host-3410-R): every child job's body, in the list's job order (creation time, then id), the first refusal
// saved for an id winning, then sequence order. It is the reference the streaming read is compared with.
func refusalsFromRetainedList(t *testing.T, s *Store) []seam.ChildResultCaptureRefusal {
	t.Helper()
	jobs, err := s.homes.Jobs.ListRetainedStrict(childJobKind)
	if err != nil {
		t.Fatalf("read the retained child list the refusal read replaced: %v", err)
	}
	type listedChild struct {
		createdAt time.Time
		id        string
		refusals  []seam.ChildResultCaptureRefusal
	}
	var children []listedChild
	for _, job := range jobs {
		var rec childOriginRecord
		if err := json.Unmarshal(job.Body, &rec); err != nil {
			continue // a body that is not a child record was passed over with a warning, not a failure
		}
		if len(rec.CaptureRefusals) == 0 {
			continue
		}
		children = append(children, listedChild{createdAt: job.CreatedAt, id: job.ID, refusals: rec.CaptureRefusals})
	}
	sort.Slice(children, func(i, j int) bool {
		if !children[i].createdAt.Equal(children[j].createdAt) {
			return children[i].createdAt.Before(children[j].createdAt)
		}
		return children[i].id < children[j].id
	})
	var all []seam.ChildResultCaptureRefusal
	ids := map[seam.OpaqueID]bool{}
	for _, child := range children {
		for _, refusal := range child.refusals {
			if ids[refusal.RefusalID] {
				continue
			}
			ids[refusal.RefusalID] = true
			all = append(all, refusal)
		}
	}
	sort.Slice(all, func(i, j int) bool { return all[i].Sequence < all[j].Sequence })
	return all
}

// writeChildEnvelope writes one child job whose body is body, as the conversation's own writes would leave it.
func writeChildEnvelope(t *testing.T, jobs *jobfiles.Store, id string, createdAt time.Time, body json.RawMessage) {
	t.Helper()
	if err := jobs.Write(jobfiles.Job{ID: id, Kind: childJobKind, Title: "refusal fixture " + id, State: jobfiles.StateDone,
		CreatedAt: createdAt, UpdatedAt: createdAt, Body: body}); err != nil {
		t.Fatalf("write the fixture child job %s: %v", id, err)
	}
}

// refusalBody is the child record that carries rows, encoded as its job body.
func refusalBody(t *testing.T, rows ...seam.ChildResultCaptureRefusal) json.RawMessage {
	t.Helper()
	body, err := json.Marshal(childOriginRecord{CaptureRefusals: rows})
	if err != nil {
		t.Fatalf("encode the fixture child record: %v", err)
	}
	return body
}

func fixtureRefusal(id string, sequence int64) seam.ChildResultCaptureRefusal {
	return seam.ChildResultCaptureRefusal{SchemaVersion: seam.ChildResultCaptureRefusalSchema, RefusalID: seam.OpaqueID(id), Sequence: sequence}
}

// childHotPath is where an active child job's envelope lives, for a test that damages or duplicates it by hand.
func childHotPath(t *testing.T, s *Store, id string) string {
	t.Helper()
	path, err := s.homes.Files.Path(jobfiles.KindFolder(childJobKind) + "/" + id + ".json")
	if err != nil {
		t.Fatalf("name the fixture child file jobs/child/%s.json: %v", id, err)
	}
	return path
}
