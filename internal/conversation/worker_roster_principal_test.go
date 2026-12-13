package conversation

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jeffpierce/gormlin/internal/homes"
	"github.com/jeffpierce/gormlin/internal/jobfiles"
	"github.com/jeffpierce/gormlin/internal/seam"
)

func rosterPrincipalFixture(t *testing.T, rows []seam.WorkProducerIdentity) (*Store, *homes.Homes) {
	t.Helper()
	return rosterPrincipalFixtureIn(t, t.TempDir(), rows)
}

// rosterPrincipalFixtureIn is rosterPrincipalFixture in a folder the caller made and removes.
func rosterPrincipalFixtureIn(t *testing.T, root string, rows []seam.WorkProducerIdentity) (*Store, *homes.Homes) {
	t.Helper()
	h, err := homes.Open(root, nil)
	if err != nil {
		t.Fatal(err)
	}
	s := NewStore(h, nil)
	if err = s.EnableTranscriptFiles(filepath.Join(root, "transcripts")); err != nil {
		t.Fatal(err)
	}
	base := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	for i, owner := range rows {
		id := rosterFixtureID(t, i)
		child := seam.OpaqueID(string(id) + "-child")
		if err := s.transcriptFiles.AppendFact(context.Background(), string(child), factMeta, ConversationMeta{Title: string(id), Revision: 1}); err != nil {
			t.Fatal(err)
		}
		admission := seam.ChildAdmission{WorkOriginID: id, OperationID: seam.OpaqueID(fmt.Sprintf("op-%d", i)), Producer: owner, ProducerRevision: 1,
			Source: seam.ConversationCoordinate{ConversationID: owner.ConversationID, StandingAgentID: owner.StandingAgentID},
			Child:  seam.ConversationCoordinate{ConversationID: child, StandingAgentID: "child-agent"}, CreatedAt: base.Add(time.Duration(i) * time.Second)}
		body, err := json.Marshal(childOriginRecord{Admission: admission})
		if err != nil {
			t.Fatal(err)
		}
		if err = h.Jobs.Write(jobfiles.Job{ID: string(id), Kind: childJobKind, State: jobfiles.StateRunning, CreatedAt: admission.CreatedAt, Body: body}); err != nil {
			t.Fatal(err)
		}
	}
	return s, h
}

func rosterFixtureID(t *testing.T, i int) seam.OpaqueID {
	digest := sha256.Sum256([]byte(t.Name()))
	return seam.OpaqueID(fmt.Sprintf("roster-%x-%d", digest[:6], i))
}

func rosterOwner(principal, resource, conversation string) seam.WorkProducerIdentity {
	return seam.WorkProducerIdentity{Kind: MessageWorkProducerKind, ResourceID: seam.OpaqueID(resource), PrincipalID: seam.OpaqueID(principal), StandingAgentID: "parent-agent", ConversationID: seam.OpaqueID(conversation)}
}

func TestWorkerRosterPrincipalBeforePagination(t *testing.T) {
	s, _ := rosterPrincipalFixture(t, []seam.WorkProducerIdentity{rosterOwner("p", "a", "parent-a"), rosterOwner("other", "b", "parent-b"), rosterOwner("p", "c", "parent-c")})
	ctx := context.Background()
	first, err := s.ReadWorkerRoster(ctx, "p", "", "", 1)
	if err != nil || len(first.Rows) != 1 || first.Rows[0].WorkOriginID != rosterFixtureID(t, 2) || first.NextCursor == "" { // newest first
		t.Fatalf("first: %+v %v", first, err)
	}
	second, err := s.ReadWorkerRoster(ctx, "p", "", first.NextCursor, 1)
	if err != nil || len(second.Rows) != 1 || second.Rows[0].WorkOriginID != rosterFixtureID(t, 0) || second.NextCursor != "" {
		t.Fatalf("second: %+v %v", second, err)
	}
	other, err := s.ReadWorkerRoster(ctx, "other", "", "", 1)
	if err != nil || len(other.Rows) != 1 || other.Rows[0].WorkOriginID != rosterFixtureID(t, 1) || other.NextCursor != "" {
		t.Fatalf("other: %+v %v", other, err)
	}
	if _, err = s.ReadWorkerRoster(ctx, "p", "", "2026-01-01T00:00:00Z|origin-0", 1); err == nil || !strings.Contains(err.Error(), "Refresh") {
		t.Fatalf("legacy cursor did not request refresh: %v", err)
	}
	if _, err = s.ReadWorkerRoster(ctx, "", "", "", 1); err == nil {
		t.Fatal("empty principal accepted")
	}
	scoped, err := makeWorkerRosterCursor(workerRosterCursor{PrincipalID: "p", ParentConversationID: "parent-a", CreatedAt: "2026-01-01T00:00:00Z", WorkOriginID: "origin"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = parseWorkerRosterCursor(scoped, "p", "parent-a"); err != nil {
		t.Fatalf("same scope refused: %v", err)
	}
}

func TestWorkerRosterUnknownAndUnreadableAssignmentsAreVisible(t *testing.T) {
	t.Run("unknown principal", func(t *testing.T) {
		s, _ := rosterPrincipalFixture(t, []seam.WorkProducerIdentity{rosterOwner("", "a", "parent")})
		// A worker saved without a principal is not this principal's worker.
		if page, err := s.ReadWorkerRoster(context.Background(), "p", "", "", 10); err != nil || len(page.Rows) != 0 {
			t.Fatalf("unknown principal: %+v %v", page, err)
		}
	})
	t.Run("unreadable child", func(t *testing.T) {
		s, h := rosterPrincipalFixture(t, nil)
		if err := h.Files.WriteJSON("jobs/child/broken.json", jobfiles.Job{ID: "broken", Kind: childJobKind, State: jobfiles.StateDone, Body: json.RawMessage(`"invalid"`)}); err != nil {
			t.Fatal(err)
		}
		if _, err := s.ReadWorkerRoster(context.Background(), "p", "", "", 10); err == nil {
			t.Fatal("unreadable worker silently omitted")
		}
	})
}

func TestWorkerRosterStopRequiresPrincipalAndExactProducer(t *testing.T) {
	ctx := context.Background()
	owner := rosterOwner("p", "resource", "parent")
	s, _ := rosterPrincipalFixture(t, []seam.WorkProducerIdentity{owner})
	origin := rosterFixtureID(t, 0)
	called := 0
	s.SetWorkerRosterProducerOpener(func(ctx, lifetime context.Context, wanted seam.WorkProducerIdentity) (*WorkProducer, error) {
		called++
		if wanted != owner {
			t.Fatalf("wrong saved producer passed: %+v", wanted)
		}
		return s.NewWorkProducer(lifetime, wanted, func(context.Context, seam.WorkProducerIdentity, int64) error { return nil })
	})
	if _, err := s.StopChildForOperator(ctx, "other", origin); err == nil || called != 0 {
		t.Fatalf("foreign principal reached producer: called=%d err=%v", called, err)
	}
	s.SetWorkerRosterProducerOpener(func(ctx, lifetime context.Context, wanted seam.WorkProducerIdentity) (*WorkProducer, error) {
		wrong := wanted
		wrong.ConversationID = "different-parent"
		return s.NewWorkProducer(lifetime, wrong, func(context.Context, seam.WorkProducerIdentity, int64) error { return nil })
	})
	if _, err := s.StopChildForOperator(ctx, "p", origin); err == nil {
		t.Fatal("different producer accepted")
	}
	s.SetWorkerRosterProducerOpener(func(ctx, lifetime context.Context, wanted seam.WorkProducerIdentity) (*WorkProducer, error) {
		return s.NewWorkProducer(lifetime, wanted, func(context.Context, seam.WorkProducerIdentity, int64) error { return nil })
	})
	result, err := s.StopChildForOperator(ctx, "p", origin)
	if err != nil || result.Disposition != "stopped" || result.Stop == nil || result.Stop.Producer != owner {
		t.Fatalf("exact stop: %+v %v", result, err)
	}
}

func TestWorkerRosterUsesExactDAGProducerFactory(t *testing.T) {
	ctx := context.Background()
	owner := rosterOwner("p", "run-id", "parent")
	owner.Kind = seam.DAGRunWorkProducerKind
	s, _ := rosterPrincipalFixture(t, []seam.WorkProducerIdentity{owner})
	called := 0
	s.SetWorkerRosterProducerOpener(func(ctx, lifetime context.Context, wanted seam.WorkProducerIdentity) (*WorkProducer, error) {
		called++
		if wanted != owner {
			t.Fatalf("wrong DAG producer: %+v", wanted)
		}
		return s.NewWorkProducer(lifetime, wanted, func(context.Context, seam.WorkProducerIdentity, int64) error { return nil })
	})
	page, err := s.ReadWorkerRoster(ctx, "p", "", "", 10)
	if err != nil || len(page.Rows) != 1 || called != 1 {
		t.Fatalf("DAG roster: %+v calls=%d err=%v", page, called, err)
	}
	result, err := s.StopChildForOperator(ctx, "p", rosterFixtureID(t, 0))
	if err != nil || result.Disposition != "stopped" || result.Stop == nil || result.Stop.Producer != owner || called != 2 {
		t.Fatalf("DAG stop: %+v calls=%d err=%v", result, called, err)
	}
}

func TestWorkerRosterStopRejectsChangedOrArchivedAssignment(t *testing.T) {
	for _, archived := range []bool{false, true} {
		t.Run(fmt.Sprint("archived=", archived), func(t *testing.T) {
			ctx := context.Background()
			s, h := rosterPrincipalFixture(t, []seam.WorkProducerIdentity{rosterOwner("p", "resource", "parent")})
			origin := rosterFixtureID(t, 0)
			if _, found, err := s.childOrigin(origin); err != nil || !found {
				t.Fatalf("load origin: %v %v", found, err)
			}
			if archived {
				job, _, err := h.Jobs.ReadRetained(string(origin))
				if err != nil {
					t.Fatal(err)
				}
				job.State = jobfiles.StateDone
				if err = h.Jobs.Write(job); err != nil {
					t.Fatal(err)
				}
				if err := h.Jobs.Archive(string(origin)); err != nil {
					t.Fatal(err)
				}
			} else {
				job, _, err := h.Jobs.ReadRetained(string(origin))
				if err != nil {
					t.Fatal(err)
				}
				var saved childOriginRecord
				if err = json.Unmarshal(job.Body, &saved); err != nil {
					t.Fatal(err)
				}
				saved.Admission.Producer.ResourceID = "different"
				job.Body, err = json.Marshal(saved)
				if err != nil {
					t.Fatal(err)
				}
				if err = h.Jobs.Write(job); err != nil {
					t.Fatal(err)
				}
			}
			called := false
			s.SetWorkerRosterProducerOpener(func(context.Context, context.Context, seam.WorkProducerIdentity) (*WorkProducer, error) {
				called = true
				return nil, nil
			})
			if _, err := s.StopChildForOperator(ctx, "p", origin); err == nil || called {
				t.Fatalf("changed/archived assignment reached producer: called=%v err=%v", called, err)
			}
		})
	}
}
