package workexecution

import (
	"context"
	"testing"

	"github.com/jeffpierce/gormlin/internal/config"
	"github.com/jeffpierce/gormlin/internal/conversation"
	"github.com/jeffpierce/gormlin/internal/seam"
)

func TestReplayGuardTurnSettlesFinalHold(t *testing.T) {
	ctx := context.Background()
	r := newRecoveryRig(t)
	r.write("held", finalHeldJob)
	r.write("away", archivedJob)
	r.pass()
	mark := r.logs.len()
	e := r.e
	e.store = conversation.NewStore(r.h, e.log)
	e.readConfig = func(context.Context) (config.Snapshot, error) { return config.Snapshot{Revision: 1}, nil }
	e.subscribe(Config{Store: e.store, JobResults: r.store})
	for _, stop := range e.unsubscribe {
		t.Cleanup(stop)
	}
	r.ended["chat-held"] = true
	_, err := e.store.AppendFrame(ctx, seam.ConversationFrame{
		FrameCoordinate: seam.FrameCoordinate{ConversationID: "chat-held"}, OperationID: "op-held",
		EventKey: "result", SchemaVersion: seam.SchemaResult, Payload: []byte(`{"outcome":"completed"}`),
	})
	if err != nil {
		t.Fatal(err)
	}
	steps, _ := e.wake.take()
	if err := e.reconcile(ctx, steps); err != nil {
		t.Fatal(err)
	}
	_, row, err := r.store.ReadForeground(ctx, seam.JobTarget{JobID: "held", JobAttemptID: "attempt"})
	if err != nil || row == nil || row.State != seam.JobResultDismissed {
		t.Errorf("turn left final hold unresolved: err=%v", err)
	}
	for _, rec := range r.logs.since(mark) {
		if rec.msg == "job result recovery pass" && asInt(rec.attrs["queued"]) != 0 {
			t.Error("turn re-queued the archived sibling")
		}
	}
}
