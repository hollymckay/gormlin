package jobcontrol

import (
	"context"

	"github.com/jeffpierce/gormlin/internal/seam"
)

// detachGate decides, before any write, whether a move may reach the Jobs
// writer. Two outcomes there mean "nothing was recorded for this move", and a
// caller can tell both from a write whose outcome is unknown:
//
//   - a fast fence already owns the execution: the move is refused with the
//     existing cancel refusal and no execution is returned. The claim records
//     no cause, so a parent cancellation and an execution deadline stopping the
//     job look the same here and the general refusal is the only true one.
//   - the waiter could not be read, or it is attached while its execution is
//     still unpublished: the move is refused as a typed pre-admission error
//     with seam.CodeJobDetachNotApplied, because the Jobs writer never saw it.
//
// The waiter is durable and listable before StartForeground publishes its
// execution, so a missing execution is not "nothing to fence". The durable
// waiter then decides: a transferred or terminal one is a settled decision the
// writer may replay (it cannot move or kill anything); an attached one is
// looked up again in case it was published meanwhile, and if it is still not
// live the move is refused, because a write admitted now could commit before the
// execution exists to claim and a fence arriving after it would find the claim
// unset and kill the already-moved process.
//
// Job principals are enforced by the writer, so this gate discloses no job to
// the caller: the fast-fence trace names no job, and the typed error carries
// only a redacted summary while the exact cause stays in the log.
func (a *Authority) detachGate(ctx context.Context, repo seam.ForegroundJobRepository, command seam.JobDetachCommand) (*execution, seam.JobDetachRefusal, error) {
	e := a.lookup(command.Target.JobTarget)
	if e == nil {
		waiter, err := repo.ReadWaiter(ctx, command.Target.JobWaiterIdentity)
		if err != nil {
			a.Logger.Warn("foreground move not applied", "receipt", true, "job_id", command.Target.JobID, "command_id", command.CommandID,
				"decision", "waiter_unreadable", "cause", err.Error(), "effect", "no write was attempted; the waiter stays as it was")
			return nil, "", detachNotApplied("waiter_unreadable",
				"the job's saved waiter could not be read, so nothing was written and the job stays as it was")
		}
		if waiter.State != seam.JobWaiterAttached {
			return nil, "", nil
		}
		if e = a.lookup(command.Target.JobTarget); e == nil {
			a.Logger.Info("foreground move not applied", "receipt", true, "job_id", command.Target.JobID, "command_id", command.CommandID,
				"waiter_id", command.Target.WaiterID, "decision", "execution_not_live",
				"effect", "the waiter is attached but its execution is not published, so no write was attempted")
			return nil, "", detachNotApplied("execution_not_live",
				"the job is still attached to a foreground execution that is not running yet, so nothing was written")
		}
	}
	if !e.allowTransfer() {
		// No job_id, no waiter_id, no command_id: a fast fence owns this
		// execution, and the trace must not disclose a job this gate cannot
		// prove the caller is allowed to see.
		a.Logger.Info("foreground move not applied", "receipt", true, "decision", "fast_fence_claimed",
			"effect", "the parent-cancel or deadline fence owns this execution, so it is not transferred")
		return nil, seam.JobDetachRefusedCancel, nil
	}
	return e, "", nil
}

// detachNotApplied is the pre-admission error shape for a move that never
// reached the Jobs writer: the code says no command was recorded and no effect
// of the move can be pending, so the same move may safely be retried. The
// store's own error never travels here: it is in the log, and the caller gets
// only this redacted summary.
func detachNotApplied(cause, effect string) seam.TypedError {
	return seam.TypedError{
		Code: seam.CodeJobDetachNotApplied, Phase: seam.PhaseValidation,
		Retryability: seam.RetrySafeNow, Fallback: seam.FallbackNever,
		Resumption: seam.ResumptionNone, Presentation: seam.PresentationTransient,
		Message: "The move to the background was not applied: " + effect + ".",
		UnderlyingCause: seam.UnderlyingCause{
			Source: "jobcontrol", Type: cause, Message: effect,
		},
	}
}
