package jobcontrol

import (
	"context"
	"time"

	"github.com/jeffpierce/gormlin/internal/seam"
)

// batchGrace is how long a foreground command keeps answering after the other
// calls of its batch are done. A command that is nearly done answers normally.
const batchGrace = 2 * time.Second

// batchMove is one foreground wait's view of its batch: the channel that closes
// when the first call of the batch finishes, and the moment it was first seen
// closed (zero before that). The wait owns it; the channel is readable from any
// goroutine, so nothing else is shared.
type batchMove struct {
	done  <-chan struct{}
	since time.Time
}

// moveForBatch moves an attached foreground waiter to the background once the
// other calls of its batch are done and batchGrace has passed, so their
// finished results reach the model instead of waiting for this command. A
// batch's first finished call is often a fast read while a build or a launched
// app keeps running in another call. It returns true when a move was
// attempted, whatever its result, so it is tried only once; a nil done (a call
// that runs alone) never moves.
func (a *Authority) moveForBatch(ctx context.Context, actor seam.JobControlActor, waiter seam.JobWaiter, e *execution, b *batchMove) bool {
	if b.done == nil {
		return false
	}
	select {
	case <-b.done:
	default:
		return false
	}
	if b.since.IsZero() {
		b.since = time.Now()
		return false
	}
	if time.Since(b.since) < batchGrace {
		return false
	}
	admission, err := a.Detach(ctx, seam.JobDetachCommand{CommandID: seam.NewOpaqueID(), Target: waiter.JobWaiterTarget, Actor: actor})
	fields := []any{"receipt", true, "job_id", e.job.JobID, "operation_id", e.job.Producer.OperationID, "waiter_id", waiter.WaiterID,
		"batch_done_at", b.since, "grace_ms", batchGrace.Milliseconds()}
	if err != nil {
		a.Logger.Warn("foreground move for a done batch failed", append(fields, "cause", err.Error(),
			"effect", "the batch waits for the command to end")...)
		return true
	}
	// A nil error is not a move: the writer may have found the job already in
	// the background, already ended, or refused before writing. Only the real
	// move earns the moved text; anything else says plainly that it did not
	// move, so the log never claims a wait was released when it was not.
	disposition := moveDisposition(admission)
	settled := []any{"disposition", disposition, "action_state", admission.Action.State, "refusal", admission.Refusal}
	if disposition == "moved_to_background" {
		a.Logger.Info("foreground moved to background: the other calls of its batch are done",
			append(fields, settled...)...)
	} else {
		a.Logger.Info("foreground move not applied: the other calls of its batch are done",
			append(append(fields, settled...), "effect", "the call re-reads the job and keeps waiting if it is still running")...)
	}
	return true
}
