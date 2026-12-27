package jobcontrol

import (
	"context"

	"github.com/jeffpierce/gormlin/internal/seam"
)

// The waiter is durable and listable before StartForeground publishes its
// execution. A transfer in that gap would leave the new execution unclaimed:
// a fast fence could kill a job that had already moved. Only a settled waiter
// can go straight to the writer for a replay or terminal result.
func (a *Authority) detachGate(ctx context.Context, repo seam.ForegroundJobRepository, command seam.JobDetachCommand) (*execution, seam.JobDetachRefusal, error) {
	e := a.lookup(command.Target.JobTarget)
	if e == nil {
		waiter, err := repo.ReadWaiter(ctx, command.Target.JobWaiterIdentity)
		if err != nil {
			a.Logger.Warn("foreground move not applied", "receipt", true, "job_id", command.Target.JobID, "command_id", command.CommandID,
				"decision", "waiter_unreadable", "cause", err.Error(), "effect", "no write was attempted")
			return nil, "", detachNotApplied("waiter_unreadable")
		}
		if waiter.State != seam.JobWaiterAttached {
			return nil, "", nil
		}
		if e = a.lookup(command.Target.JobTarget); e == nil {
			a.Logger.Info("foreground move not applied", "receipt", true, "job_id", command.Target.JobID, "command_id", command.CommandID,
				"waiter_id", command.Target.WaiterID, "decision", "execution_not_live",
				"cause", "the waiter is attached but its execution is not published", "effect", "no write was attempted")
			return nil, "", detachNotApplied("execution_not_live")
		}
	}
	if !e.allowTransfer() {
		// The claim does not distinguish a deadline from a parent cancellation.
		// Correlate by the request alone, without disclosing the job.
		a.Logger.Info("foreground move not applied", "receipt", true, "command_id", command.CommandID, "decision", "fast_fence_claimed",
			"cause", "a parent cancellation or deadline is stopping the job", "effect", "no transfer was attempted")
		return nil, seam.JobDetachRefusedCancel, nil
	}
	return e, "", nil
}

// The writer has not checked the principal. Keep job state and storage errors
// in the host log, not the reply.
func detachNotApplied(cause string) seam.TypedError {
	const message = "The move to the background was refused. Nothing was moved or recorded. You can try again."
	return seam.TypedError{
		Code: seam.CodeJobDetachNotApplied, Phase: seam.PhaseValidation,
		Retryability: seam.RetrySafeNow, Fallback: seam.FallbackNever,
		Resumption: seam.ResumptionNone, Presentation: seam.PresentationTransient,
		Message: message,
		UnderlyingCause: seam.UnderlyingCause{
			Source: "jobcontrol", Type: cause, Message: message,
		},
	}
}
