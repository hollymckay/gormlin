package jobs

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/jeffpierce/gormlin/internal/filestore"
	"github.com/jeffpierce/gormlin/internal/jobfiles"
	"github.com/jeffpierce/gormlin/internal/seam"
)

type owedCase struct {
	name   string
	mutate func(b *body)
	owed   bool
}

func owedFixture() body {
	target := seam.JobTarget{JobID: "job", JobAttemptID: "attempt"}
	parent := seam.JobParent{Conversation: seam.ConversationCoordinate{ConversationID: "parent", StandingAgentID: "agent"}}
	result := seam.JobTerminalResult{SchemaVersion: seam.JobTerminalResultSchema, Source: target, SourceReceiptID: "receipt", WaiterID: "waiter", Parent: parent, Outcome: seam.JobSucceeded}
	return body{Record: seam.JobRecord{JobTarget: target, ReceiptID: "receipt", State: seam.JobTerminal, Outcome: seam.JobSucceeded}, Waiter: &seam.JobWaiter{
		JobWaiterTarget:     seam.JobWaiterTarget{JobWaiterIdentity: seam.JobWaiterIdentity{JobTarget: target, WaiterID: "waiter"}},
		JobForegroundIntent: seam.JobForegroundIntent{Parent: parent}, State: seam.JobWaiterTerminal, TransferCommandID: "detach", TransferReceiptID: "detach-receipt",
	}, Delivery: &seam.JobResultOutboxRecord{ResultID: resultIdentity(result), Result: result, State: seam.JobResultEnrolled}}
}

// Manual archive classifies a retained foreground result.
func TestResultOwedClassifiesTheRetainedResult(t *testing.T) {
	files, err := filestore.New(t.TempDir(), nil)
	if err != nil {
		t.Fatal(err)
	}
	s := newStore(files, jobfiles.New(files, nil), nil)
	cases := []owedCase{
		{"no waiter, no delivery", func(b *body) { b.Waiter, b.Delivery = nil, nil }, false},
		{"the caller received the result in line", func(b *body) { b.Waiter.TransferCommandID, b.Delivery = "", nil }, false},
		{"its waiter is still attached", func(b *body) {
			b.Waiter.TransferCommandID, b.Waiter.State, b.Delivery = "", seam.JobWaiterAttached, nil
		}, false},
		{"handed to the parent, no delivery recorded", func(b *body) { b.Delivery = nil }, true},
		{"a delivery but no waiter", func(b *body) { b.Waiter = nil }, true},
		{"a delivery for a waiter never handed over", func(b *body) { b.Waiter.TransferCommandID = "" }, true},
		{"delivery pending", func(b *body) { b.Delivery.State = seam.JobResultPending }, true},
		{"delivery held", func(b *body) { b.Delivery.State = seam.JobResultHeld }, true},
		{"enrolled by this run", func(b *body) { b.DeliveryEpoch = s.deliveryEpoch }, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			b := owedFixture()
			tc.mutate(&b)
			raw, err := json.Marshal(b)
			if err != nil {
				t.Fatal(err)
			}
			job := jobfiles.Job{ID: "job", Kind: Kind, State: jobfiles.StateDone, Body: raw}
			owed, why, err := s.ResultOwed(context.Background(), job)
			if err != nil || owed != tc.owed || (owed && why == "") {
				t.Fatalf("owed=%v why=%q err=%v, want owed=%v", owed, why, err, tc.owed)
			}
		})
	}
}

// An earlier run's enrolled wake counts as delivered only when the parent's transcript shows it.
func TestAWakeEnrolledByAnEarlierRunIsOwedUntilTheParentShowsIt(t *testing.T) {
	files, err := filestore.New(t.TempDir(), nil)
	if err != nil {
		t.Fatal(err)
	}
	s := newStore(files, jobfiles.New(files, nil), nil)
	b := owedFixture()
	b.DeliveryEpoch = "an-earlier-run"
	recorded := time.Date(2026, 12, 13, 23, 56, 20, 0, time.UTC)
	b.Delivery.CreatedAt = recorded
	raw, _ := json.Marshal(b)
	job := jobfiles.Job{ID: "job", Kind: Kind, State: jobfiles.StateDone, Body: raw}
	ask := func() (bool, error) { owed, _, err := s.ResultOwed(context.Background(), job); return owed, err }
	if owed, err := ask(); err != nil || !owed {
		t.Fatalf("with no transcript check available it must be owed: %v %v", owed, err)
	}
	for _, tc := range []struct {
		name    string
		done    bool
		err     error
		owed    bool
		wantErr bool
	}{
		{"the parent shows it", true, nil, false, false},
		{"the parent does not show it", false, nil, true, false},
		{"the parent cannot be read", false, errors.New("disk said no"), false, true},
		{"the parent conversation is gone", false, seam.TypedError{Code: seam.CodeConversationMissing, Message: "gone"}, false, true},
	} {
		s.observerMu.Lock()
		s.committed = func(_ context.Context, _ seam.OpaqueID, _ string, notBefore time.Time) (bool, error) {
			// The check reads back to when the result was recorded, past any context floor.
			if !notBefore.Equal(recorded) {
				t.Errorf("%s: transcript read bounded at %v, want the delivery record time %v", tc.name, notBefore, recorded)
			}
			return tc.done, tc.err
		}
		s.observerMu.Unlock()
		owed, err := ask()
		if owed != tc.owed || (err != nil) != tc.wantErr {
			t.Errorf("%s: owed=%v err=%v", tc.name, owed, err)
		}
	}
}

func TestManualArchiveRefusal(t *testing.T) {
	r := newArchiveRig(t)
	b := owedFixture()
	job, err := jobFromBody(b)
	if err != nil {
		t.Fatal(err)
	}
	if err = r.s.RefuseArchive(job); !errors.Is(err, ErrResultOwed) {
		t.Fatalf("owed refusal: %v", err)
	}
	b.Delivery = nil
	b.Waiter = nil
	b.Record.JobAttemptID = ""
	job, err = jobFromBody(b)
	if err != nil {
		t.Fatal(err)
	}
	if err = r.s.RefuseArchive(job); err == nil || errors.Is(err, ErrResultOwed) {
		t.Fatalf("invalid identity passed as evidence: %v", err)
	}
}
