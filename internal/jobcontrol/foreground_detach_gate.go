package jobcontrol

import (
	"context"

	"github.com/jeffpierce/gormlin/internal/seam"
)

// detachGate decides, before any write, whether a move may reach the Jobs
// writer. Its authority rule is TransferWaiter's exact one: a job with a
// recorded principal may only be moved by that principal, and the host is
// deliberately not compared, so any endpoint of the owner may move its own job
// (gormlin:185). The rule runs before this gate reads any waiter state or takes
// the one-way foreground claim: a denial observes nothing and claims nothing,
// so it cannot stop the owner's later move.
//
// A move refused here never reached the writer, so it is the one pre-admission
// error (seam.CodeJobDetachNotApplied): a missing record, an unreadable one, a
// different principal, an execution that is not the named foreground waiter and
// a waiter whose execution is not yet published all look the same to the
// caller, and the exact reason stays in the host log. Nothing was recorded, so
// the same command id may safely be retried.
//
// The waiter is durable and listable before StartForeground publishes its
// execution. A settled (transferred or terminal) waiter goes straight to the
// writer, which can only replay or report it. An attached waiter whose
// execution is still not live is refused before a write, because a transfer
// admitted now could commit before the execution exists to take the claim, and
// a fence arriving after it would kill a job that had already moved.
func (a *Authority) detachGate(ctx context.Context, repo seam.ForegroundJobRepository, command seam.JobDetachCommand) (*execution, seam.JobDetachRefusal, error) {
	// Mirror the writer's identity rule, so an incomplete request cannot take
	// the one-way claim a later, complete move must still be able to take.
	if !detachIdentityComplete(command) {
		return nil, "", problem(seam.CodeJobInvalid, "detach command identity is incomplete")
	}
	if e := a.lookup(command.Target.JobTarget); e != nil {
		// Live: the published job record supplies the principal, and no store
		// read is needed to decide whether this actor may move the execution.
		return a.detachLiveGate(command, e)
	}
	// Not live: decide the principal from the retained record before reading
	// any waiter state, so a denial cannot learn what the waiter holds.
	record, err := a.Store.Get(ctx, command.Target.JobTarget)
	if err != nil {
		return a.detachRefusedBeforeWrite(command, "job_unreadable", err.Error())
	}
	if !detachPrincipalAllows(record, command) {
		return a.detachRefusedBeforeWrite(command, "principal_denied", "the actor is not the job's principal")
	}
	waiter, err := repo.ReadWaiter(ctx, command.Target.JobWaiterIdentity)
	if err != nil {
		return a.detachRefusedBeforeWrite(command, "waiter_unreadable", err.Error())
	}
	if waiter.State != seam.JobWaiterAttached {
		// A settled waiter is the writer's to replay or report; it cannot move
		// or kill anything.
		return nil, "", nil
	}
	e := a.lookup(command.Target.JobTarget)
	if e == nil {
		return a.detachRefusedBeforeWrite(command, "execution_not_live",
			"the waiter is attached but its execution is not published")
	}
	// The execution may have been published since the first lookup; the same
	// authorization and exact-waiter rule apply to it.
	return a.detachLiveGate(command, e)
}

// detachLiveGate is the decision for one published execution. It never reads
// the store: the live job record and waiter identity are enough.
func (a *Authority) detachLiveGate(command seam.JobDetachCommand, e *execution) (*execution, seam.JobDetachRefusal, error) {
	if !detachPrincipalAllows(e.job, command) {
		return a.detachRefusedBeforeWrite(command, "principal_denied", "the actor is not the job's principal")
	}
	if e.waiter == (seam.JobWaiterIdentity{}) || e.waiter != command.Target.JobWaiterIdentity {
		// A background execution has no waiter, and another waiter is not the
		// foreground execution this command names; reject either as background
		// before the claim changes.
		return a.detachRefusedBeforeWrite(command, "waiter_mismatch", "the live execution is not the named foreground waiter")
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

// detachPrincipalAllows is TransferWaiter's principal rule: a recorded
// principal must equal the qualified actor's principal. A record without a
// principal keeps the accepted actor, and the host is not matched.
func detachPrincipalAllows(job seam.JobRecord, command seam.JobDetachCommand) bool {
	p := job.Producer.PrincipalID
	return p == "" || p == command.Actor.Endpoint.PrincipalID
}

// detachIdentityComplete mirrors the writer's validateDetach identity rule.
func detachIdentityComplete(command seam.JobDetachCommand) bool {
	return command.CommandID != "" && command.Target.JobID != "" && command.Target.JobAttemptID != "" &&
		command.Target.WaiterID != "" && command.Actor.Endpoint.PrincipalID != "" && command.Actor.Endpoint.HostID != ""
}

// detachRefusedBeforeWrite is the single pre-admission answer for a move this
// gate could not authorize or observe. The code, cause and message are the same
// for a missing record, a read failure, a denial and an unpublished execution,
// so the reply cannot be used to probe another principal's jobs; the exact
// reason and the requested coordinates stay in the host log.
func (a *Authority) detachRefusedBeforeWrite(command seam.JobDetachCommand, decision, cause string) (*execution, seam.JobDetachRefusal, error) {
	a.Logger.Warn("foreground move not applied", "receipt", true, "job_id", command.Target.JobID, "command_id", command.CommandID,
		"waiter_id", command.Target.WaiterID, "decision", decision, "cause", cause,
		"effect", "no write was attempted and no transfer claim was taken")
	return nil, "", detachNotApplied()
}

// detachNotAppliedCause is the one cause Type every pre-admission refusal
// carries, so the reply cannot disclose which check refused the move.
const detachNotAppliedCause = "move_not_applied"

// detachNotApplied is the pre-admission error shape for a move that never
// reached the Jobs writer. UnderlyingCause carries no per-case detail: its
// Type is the same for every refusal, so the reply cannot tell a job that is
// absent from one the caller may not see. The store's own error never travels
// here; it is in the log, and the caller gets only this redacted summary.
func detachNotApplied() seam.TypedError {
	const message = "The move to the background was refused. Nothing was moved or recorded. You can try again."
	return seam.TypedError{
		Code: seam.CodeJobDetachNotApplied, Phase: seam.PhaseValidation,
		Retryability: seam.RetrySafeNow, Fallback: seam.FallbackNever,
		Resumption: seam.ResumptionNone, Presentation: seam.PresentationTransient,
		Message: message,
		UnderlyingCause: seam.UnderlyingCause{
			Source: "jobcontrol", Type: detachNotAppliedCause, Message: message,
		},
	}
}
