package jobs

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"testing"
	"time"

	"github.com/jeffpierce/gormlin/internal/homes"
	"github.com/jeffpierce/gormlin/internal/seam"
)

func TestDetachedResultRecoveryRefillsAndRetries(t *testing.T) {
	ctx := context.Background()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	h, err := homes.Open(t.TempDir(), log)
	if err != nil {
		t.Fatal(err)
	}
	s := NewStore(h, log)
	stamp := time.Now().UTC()
	for i := 0; i < 505; i++ {
		id := seam.OpaqueID(fmt.Sprintf("j%04d", i))
		target := seam.JobTarget{JobID: id, JobAttemptID: "attempt"}
		b := body{Record: seam.JobRecord{JobTarget: target, ReceiptID: "receipt", State: seam.JobTerminal, Outcome: seam.JobInterrupted, ReasonCode: "interrupted", CreatedAt: stamp.Add(time.Duration(i) * time.Millisecond), UpdatedAt: stamp}, Waiter: &seam.JobWaiter{JobWaiterTarget: seam.JobWaiterTarget{JobWaiterIdentity: seam.JobWaiterIdentity{JobTarget: target, WaiterID: "waiter"}}, State: seam.JobWaiterTerminal, TransferCommandID: "transfer", JobForegroundIntent: seam.JobForegroundIntent{Parent: seam.JobParent{Conversation: seam.ConversationCoordinate{ConversationID: id}}}}}
		if err := s.save(b); err != nil {
			t.Fatal(err)
		}
	}
	if err := h.Jobs.Archive("j0001"); err != nil {
		t.Fatal(err)
	}
	done := map[seam.OpaqueID]bool{}
	unreadable := true
	observe := func(_ context.Context, id seam.OpaqueID, _ string, _ time.Time) (bool, error) {
		if id == "j0000" && unreadable {
			return false, errors.New("transcript unavailable")
		}
		return done[id], nil
	}
	if _, err := s.RebuildOutbox(ctx, observe); err != nil {
		t.Fatal(err)
	}
	unreadableBody, err := s.loadRetained(seam.JobTarget{JobID: "j0000"})
	if err != nil || unreadableBody.Delivery == nil || unreadableBody.Delivery.ReasonCode != "job_result_source_evidence_unavailable" {
		t.Fatalf("unreadable cause was not retained: %v", err)
	}
	for pass := 0; pass < 300 && len(done) < 503; pass++ {
		rows, err := s.PendingJobResults(ctx, 100)
		if err != nil {
			t.Fatal(err)
		}
		for _, row := range rows {
			id := row.Result.Source.JobID
			pub := seam.JobResultPublication{ResultID: row.ResultID, ReceiptID: "publication", Wake: seam.WakeAdmission{SchemaVersion: seam.WakeAdmissionSchema, WorkOriginID: "wake", CommandID: "command", OperationID: "operation", TraceID: "trace", ReceiptID: "wake-receipt", ProducerRevision: 1, WakeSequence: 1, Frame: seam.FrameCoordinate{FrameID: "frame"}}}
			if _, err := s.RecordJobResultDelivery(ctx, row.ResultID, row.Revision, seam.JobResultDelivery{State: seam.JobResultEnrolled, Publication: &pub}); err != nil {
				t.Fatal(err)
			}
			done[id] = true
		}
	}
	if len(s.outbox) != 0 || len(s.outboxByJob) != 0 {
		t.Fatalf("settled entries remained in bounded queue: %d/%d", len(s.outbox), len(s.outboxByJob))
	}
	if len(done) != 503 {
		t.Fatalf("expected 503 readable results, got %d", len(done))
	}
	unreadable = false
	for pass := 0; pass < 20 && !done["j0000"]; pass++ {
		rows, err := s.PendingJobResults(ctx, 100)
		if err != nil {
			t.Fatal(err)
		}
		for _, row := range rows {
			if row.Result.Source.JobID == "j0000" {
				done["j0000"] = true
			}
		}
	}
	if !done["j0000"] {
		t.Fatal("unreadable parent was not retried")
	}
	archived, err := s.loadRetained(seam.JobTarget{JobID: "j0001"})
	if err != nil || archived.Delivery != nil || done["j0001"] {
		t.Fatalf("archived job unexpectedly entered recovery: %v", err)
	}
	delete(done, "j0000") // The parent still lacks the result on restart.
	restarted := NewStore(h, log)
	if _, err := restarted.RebuildOutbox(ctx, observe); err != nil {
		t.Fatal(err)
	}
	expected := resultIdentity(seam.JobTerminalResult{Source: seam.JobTarget{JobID: "j0000", JobAttemptID: "attempt"}, SourceReceiptID: "receipt", WaiterID: "waiter"})
	held, _, _, err := restarted.ReadJobResultSource(ctx, expected)
	if err != nil || held.ResultID != expected {
		t.Fatalf("stable result identity lost: %v", err)
	}
}

func TestRecoveryIgnoresArchivedDelivery(t *testing.T) {
	r := newArchiveRig(t)
	b := owedFixture()
	b.Delivery.State = seam.JobResultPending
	if err := r.s.save(b); err != nil {
		t.Fatal(err)
	}
	if err := r.h.Jobs.Archive("job"); err != nil {
		t.Fatal(err)
	}
	r.s.committed = func(context.Context, seam.OpaqueID, string, time.Time) (bool, error) { return false, nil }
	rows, err := r.s.PendingJobResults(context.Background(), 10)
	if err != nil || len(rows) != 0 {
		t.Fatalf("recovered %d archived rows: %v", len(rows), err)
	}
}
