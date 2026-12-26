package dagcontrol_test

import (
	"strings"

	"github.com/jeffpierce/gormlin/internal/seam"
)

// answeredStop leaves what a process leaves that dies right after a Stop was
// answered: the answer is saved on the run, and its result was not captured.
// "in the turn" lets the task's second turn run first.
func (r *turnRig) answeredStop(id seam.OpaqueID, action string) {
	action, midTurn := strings.CutSuffix(action, " in the turn")
	if midTurn {
		r.turns.(*heldTurns).release()
		r.conversations.SignalTaskTurn()
		r.until("the second turn", func() bool { return len(r.provider.seen("play")) == 2 })
	}
	r.service.Close()
	r.executor.Close()
	command := seam.DAGTaskCommand{Endpoint: r.endpoint, CommandID: seam.NewOpaqueID(), Action: seam.DAGTaskAction(action), RunID: id}
	if command.Action == seam.DAGActionCancel {
		command.TaskID = r.task(id, "play").TaskID
	}
	decision, _, err := r.store.PrepareStop(r.ctx, command)
	if err != nil {
		r.t.Fatal(err)
	}
	if _, err = r.store.RecordStop(r.ctx, decision); err != nil {
		r.t.Fatal(err)
	}
	pending, err := r.store.PendingCancelsAll(r.ctx)
	if err != nil || len(pending) != 1 {
		r.t.Fatal(err)
	}
	if err = r.store.RecordCancelResponse(r.ctx, id, pending[0].AttemptID, pending[0].CommandID, string(seam.CompletedBeforeCancel)); err != nil {
		r.t.Fatal(err)
	}
}
