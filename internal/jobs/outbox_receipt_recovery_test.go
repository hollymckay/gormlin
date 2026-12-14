package jobs

import (
	"context"
	"io"
	"log/slog"
	"reflect"
	"testing"
	"time"

	"github.com/jeffpierce/gormlin/internal/homes"
	"github.com/jeffpierce/gormlin/internal/seam"
)

func TestHeldJobResultRetainsPublicationAcrossRestart(t *testing.T) {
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
	pub := &seam.JobResultPublication{ResultID: id, ReceiptID: "publication", Wake: seam.WakeAdmission{SchemaVersion: seam.WakeAdmissionSchema, WorkOriginID: "wake", CommandID: "command", OperationID: "operation", TraceID: "trace", ReceiptID: "wake-receipt", ProducerRevision: 1, WakeSequence: 1, Frame: seam.FrameCoordinate{FrameID: "frame"}}}
	row := seam.JobResultOutboxRecord{ResultID: id, Result: result, State: seam.JobResultPending, Publication: pub, CreatedAt: at, UpdatedAt: at}
	b := body{Record: seam.JobRecord{JobTarget: target, ReceiptID: "source-receipt", State: seam.JobTerminal, Outcome: seam.JobInterrupted, ReasonCode: "interrupted", CreatedAt: at, UpdatedAt: at}, Waiter: &seam.JobWaiter{JobWaiterTarget: seam.JobWaiterTarget{JobWaiterIdentity: seam.JobWaiterIdentity{JobTarget: target, WaiterID: "waiter"}}, State: seam.JobWaiterTerminal, TransferCommandID: "transfer"}, Delivery: &row}
	if err = s.save(b); err != nil {
		t.Fatal(err)
	}
	s.outbox[id] = &row
	s.outboxByJob[target] = id
	held, err := s.RecordJobResultDelivery(ctx, id, 0, seam.JobResultDelivery{State: seam.JobResultHeld, ReasonCode: "job_result_source_evidence_unavailable"})
	if err != nil || !reflect.DeepEqual(held.Publication, pub) {
		t.Fatalf("held receipt lost: %+v %v", held, err)
	}
	restarted := NewStore(h, log)
	if _, err = restarted.RebuildOutbox(ctx, func(context.Context, seam.OpaqueID, string, time.Time) (bool, error) { return false, nil }); err != nil {
		t.Fatal(err)
	}
	saved, _, _, err := restarted.ReadJobResultSource(ctx, id)
	if err != nil || !reflect.DeepEqual(saved.Publication, pub) {
		t.Fatalf("reopened receipt lost: %+v %v", saved, err)
	}
	changed := *pub
	changed.ReceiptID = "different"
	if _, err = restarted.RecordJobResultDelivery(ctx, id, saved.Revision, seam.JobResultDelivery{State: seam.JobResultHeld, Publication: &changed}); err == nil {
		t.Fatal("conflicting receipt replaced retained publication")
	}
}
