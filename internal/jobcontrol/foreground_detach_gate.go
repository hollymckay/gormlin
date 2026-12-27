package jobcontrol

import (
	"context"

	"github.com/jeffpierce/gormlin/internal/seam"
)

// A live execution carries the admitted producer and waiter, so authorization
// needs no store read. Before publication the waiter is already durable and
// listable. Only a settled waiter may go straight to the writer in that gap:
// moving an attached one would let a later fast fence kill a moved job.
func (a *Authority) detachGate(ctx context.Context, repo seam.ForegroundJobRepository, command seam.JobDetachCommand) (*execution, seam.JobDetachRefusal, error) {
	actor := command.Actor.Endpoint
	target := command.Target.JobWaiterIdentity
	// Mirror the writer's validateDetach before the one-way claim.
	if command.CommandID == "" || actor.PrincipalID == "" || actor.HostID == "" ||
		target.JobID == "" || target.JobAttemptID == "" || target.WaiterID == "" {
		return a.detachRefusedBeforeWrite(command, "identity_incomplete", "detach command identity is incomplete")
	}
	e := a.lookup(target.JobTarget)
	if e == nil {
		job, err := a.Store.Get(ctx, target.JobTarget)
		if err != nil {
			return a.detachRefusedBeforeWrite(command, "job_unreadable", err.Error())
		}
		if !foregroundPrincipalAllows(job.Producer.PrincipalID, actor.PrincipalID) {
			return a.detachRefusedBeforeWrite(command, "principal_denied", "the actor is not the job's principal")
		}
		waiter, err := repo.ReadWaiter(ctx, target)
		if err != nil {
			return a.detachRefusedBeforeWrite(command, "waiter_unreadable", err.Error())
		}
		switch waiter.State {
		case seam.JobWaiterTerminal, seam.JobWaiterTransferred:
			return nil, "", nil
		case seam.JobWaiterAttached:
			if e = a.lookup(target.JobTarget); e == nil {
				return a.detachRefusedBeforeWrite(command, "execution_not_live", "the waiter is attached but its execution is not published")
			}
		default:
			return a.detachRefusedBeforeWrite(command, "waiter_unreadable", "the retained waiter has an unknown state")
		}
	}
	// Also authorize a newly published execution. A background execution's
	// zero waiter cannot match the complete identity required above.
	if !foregroundPrincipalAllows(e.job.Producer.PrincipalID, actor.PrincipalID) {
		return a.detachRefusedBeforeWrite(command, "principal_denied", "the actor is not the job's principal")
	}
	if e.waiter != target {
		return a.detachRefusedBeforeWrite(command, "waiter_mismatch", "the live execution is not the named foreground waiter")
	}
	// Directly before the one-way claim: a context that already ended cannot
	// write, and claiming first would cost a waiting fast fence its kill-first path.
	if err := ctx.Err(); err != nil {
		return a.detachRefusedBeforeWrite(command, "context_ended", err.Error())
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

func (a *Authority) detachRefusedBeforeWrite(command seam.JobDetachCommand, decision, cause string) (*execution, seam.JobDetachRefusal, error) {
	a.Logger.Warn("foreground move not applied", "receipt", true, "job_id", command.Target.JobID, "command_id", command.CommandID,
		"waiter_id", command.Target.WaiterID, "decision", decision, "cause", cause,
		"effect", "no write was attempted and no transfer claim was taken")
	return nil, "", detachNotApplied()
}

// Even the cause type reaches the worker. Only the host log distinguishes a
// missing or unreadable job from one that belongs to another principal.
func detachNotApplied() seam.TypedError {
	const message = "The move to the background was refused. Nothing was moved or recorded. You can try again."
	return seam.TypedError{
		Code: seam.CodeJobDetachNotApplied, Phase: seam.PhaseValidation,
		Retryability: seam.RetrySafeNow, Fallback: seam.FallbackNever,
		Resumption: seam.ResumptionNone, Presentation: seam.PresentationTransient,
		Message: message,
		UnderlyingCause: seam.UnderlyingCause{
			Source: "jobcontrol", Type: "move_not_applied", Message: message,
		},
	}
}
