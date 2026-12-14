package jobs

import (
	"context"
	"io"
	"log/slog"
	"testing"
	"time"

	"github.com/jeffpierce/gormlin/internal/homes"
	"github.com/jeffpierce/gormlin/internal/seam"
)

// A result whose wake outcome is unknown stays held: recording the same hold again does not rewrite the job
// file, and a recovery scan neither re-queues it nor reads its parent transcript.
func TestFinalHeldJobResultIsNotRewrittenOrRequeued(t *testing.T) {
	ctx := context.Background()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	h, err := homes.Open(t.TempDir(), log)
	if err != nil {
		t.Fatal(err)
	}
	s := NewStore(h, log)
	target := seam.JobTarget{JobID: "job", JobAttemptID: "attempt"}
	at := time.Now().UTC()
	result := seam.JobTerminalResult{Source: target, SourceReceiptID: "source-receipt", WaiterID: "waiter"}
	id := resultIdentity(result)
	row := seam.JobResultOutboxRecord{ResultID: id, Result: result, State: seam.JobResultPending, CreatedAt: at, UpdatedAt: at}
	b := body{Record: seam.JobRecord{JobTarget: target, ReceiptID: "source-receipt", State: seam.JobTerminal, Outcome: seam.JobCancelled, ReasonCode: "cancel_requested_group_stopped", CreatedAt: at, UpdatedAt: at},
		Waiter: &seam.JobWaiter{JobWaiterTarget: seam.JobWaiterTarget{JobWaiterIdentity: seam.JobWaiterIdentity{JobTarget: target, WaiterID: "waiter"}}, State: seam.JobWaiterTerminal, TransferCommandID: "transfer"}, Delivery: &row}
	if err = s.save(b); err != nil {
		t.Fatal(err)
	}
	s.outbox[id], s.outboxByJob[target] = &row, id

	held := seam.JobResultDelivery{State: seam.JobResultHeld, ReasonCode: "job_result_delivery_unknown"}
	first, err := s.RecordJobResultDelivery(ctx, id, 0, held)
	if err != nil {
		t.Fatal(err)
	}
	if !JobResultHoldIsFinal(first.ReasonCode) {
		t.Fatalf("reason %q not final", first.ReasonCode)
	}
	stamp := s.jobs.RetainedStamp()

	// The same hold arriving again (a queued held row published again) changes nothing.
	again := first
	s.outbox[id], s.outboxByJob[target] = &again, id
	second, err := s.RecordJobResultDelivery(ctx, id, again.Revision, held)
	if err != nil {
		t.Fatal(err)
	}
	if second.Revision != first.Revision || !second.UpdatedAt.Equal(first.UpdatedAt) {
		t.Fatalf("same hold moved the record: %+v -> %+v", first, second)
	}
	if got := s.jobs.RetainedStamp(); got != stamp {
		t.Fatalf("same hold rewrote the job file: stamp %+v -> %+v", stamp, got)
	}
	if _, queued := s.outboxByJob[target]; queued {
		t.Fatal("same hold left the result in the queue")
	}

	// A recovery scan leaves it held and does not read the parent transcript.
	reads := 0
	n, err := s.RebuildOutbox(ctx, func(context.Context, seam.OpaqueID, string, time.Time) (bool, error) { reads++; return false, nil })
	if err != nil || n != 0 || reads != 0 {
		t.Fatalf("rebuild queued=%d reads=%d err=%v", n, reads, err)
	}
	if _, queued := s.outboxByJob[target]; queued {
		t.Fatal("recovery re-queued a result whose wake outcome is unknown")
	}
	if got := s.jobs.RetainedStamp(); got != stamp {
		t.Fatalf("recovery rewrote the job file: stamp %+v -> %+v", stamp, got)
	}

	// A hold that retrying can change is still re-queued.
	transient := seam.JobResultDelivery{State: seam.JobResultHeld, ReasonCode: "job_result_publication_held"}
	s.outbox[id], s.outboxByJob[target] = &second, id
	if _, err = s.RecordJobResultDelivery(ctx, id, second.Revision, transient); err != nil {
		t.Fatal(err)
	}
	if n, err = s.RebuildOutbox(ctx, func(context.Context, seam.OpaqueID, string, time.Time) (bool, error) { return false, nil }); err != nil || n != 1 {
		t.Fatalf("transient hold not re-queued: n=%d err=%v", n, err)
	}
}
