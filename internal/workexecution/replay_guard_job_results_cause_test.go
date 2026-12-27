package workexecution

import (
	"context"
	"log/slog"
	"slices"
	"testing"

	"github.com/jeffpierce/gormlin/internal/jobs"
	"github.com/jeffpierce/gormlin/internal/seam"
)

func TestReplayGuardJobResultsPassSkipsRefusedWrites(t *testing.T) {
	outbox := &refusingOutbox{healthy: "result-5", err: &jobs.Error{Code: seam.CodeJobConflict}}
	ids := []seam.OpaqueID{"result-1", "result-2", "result-3", "result-4", outbox.healthy}
	for _, id := range ids {
		outbox.rows = append(outbox.rows, seam.JobResultOutboxRecord{ResultID: id, Revision: 1})
	}
	e := &Executor{jobResults: outbox, jobPublisher: publishingPublisher{outbox}, log: slog.New(slog.DiscardHandler)}
	e.wake.init()
	e.deliverJobResults(context.Background(), 1)
	if outbox.saved.State != seam.JobResultEnrolled {
		t.Errorf("fifth result not enrolled: state=%q", outbox.saved.State)
	}
	for _, id := range ids {
		if n := outbox.attempts[id]; n != 1 {
			t.Errorf("%s attempted %d times, want once", id, n)
		}
	}
	if steps, reasons := e.wake.take(); steps.jobs {
		t.Errorf("only refused writes remain, but another pass is owed: %s", reasons)
	}
	if !e.retry.failing(owed{recovery: true}) {
		t.Error("recovery retry not armed")
	}
}

type publishingPublisher struct{ outbox *refusingOutbox }

func (p publishingPublisher) PublishJobResult(ctx context.Context, id seam.OpaqueID, _ uint64) (seam.JobResultPublication, error) {
	pub := seam.JobResultPublication{ResultID: id}
	_, err := p.outbox.RecordJobResultDelivery(ctx, id, 1, seam.JobResultDelivery{State: seam.JobResultEnrolled, Publication: &pub})
	if err == nil {
		return pub, nil
	}
	return pub, &seam.JobResultRetentionError{Err: err}
}

type refusingOutbox struct {
	rows     []seam.JobResultOutboxRecord
	healthy  seam.OpaqueID
	saved    seam.JobResultDelivery
	attempts map[seam.OpaqueID]int
	err      error
}

func (o *refusingOutbox) PendingJobResults(_ context.Context, limit int) ([]seam.JobResultOutboxRecord, error) {
	return slices.Clone(o.rows[:min(limit, len(o.rows))]), nil
}

func (o *refusingOutbox) RecordJobResultDelivery(_ context.Context, id seam.OpaqueID, _ int64, delivery seam.JobResultDelivery) (seam.JobResultOutboxRecord, error) {
	if o.attempts == nil {
		o.attempts = make(map[seam.OpaqueID]int)
	}
	o.attempts[id]++
	if id == o.healthy {
		for i, row := range o.rows {
			if row.ResultID == id {
				o.saved = delivery
				o.rows = slices.Delete(o.rows, i, i+1)
				return row, nil
			}
		}
	}
	return seam.JobResultOutboxRecord{}, o.err
}
