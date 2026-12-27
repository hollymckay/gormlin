package jobcontrol

import (
	"context"
	"fmt"
	"slices"

	"github.com/jeffpierce/gormlin/internal/seam"
)

// jobOutputQuotaReason is the exact loss reason joboutput records (its
// lossJobQuota) when a chunk would exceed the job's own output quota. A
// foreground call is moved to the background only for this reason: a live
// capture always also reports unobserved_tail while it is open, so that reason
// alone says nothing about bytes that were lost.
const jobOutputQuotaReason = "job_quota"

// moveForQuota moves an attached foreground waiter to the background once the
// job's own output quota dropped bytes, so the model can read what was kept and
// decide what to do (inspect the job's output from cursor zero, or cancel a
// still-live job) instead of waiting behind a call whose output is already
// truncated.
//
// The decision reads the live capture's in-memory coverage: it waits for the
// execution's ready signal and reads no store. The capture is published before
// ready closes and never replaced, so the pointer is safe to read here, and a
// nil capture (no output was opened) is never a quota. It returns
// attempted=true when a move was attempted, whatever its result, so the caller
// tries it only once; err is a real failure to read coverage or to settle the
// move, carrying the job and waiter ids. The caller rereads the durable waiter
// before it acts on err: a failed write can still have committed, and a job that
// moved or ended meanwhile owes the model no error.
func (a *Authority) moveForQuota(ctx context.Context, actor seam.JobControlActor, waiter seam.JobWaiter, e *execution) (attempted bool, err error) {
	coverage, ok, err := liveOutputCoverage(ctx, e)
	if err != nil || !ok || !slices.Contains(coverage.LossReasons, jobOutputQuotaReason) {
		return false, err
	}
	admission, err := a.Detach(ctx, seam.JobDetachCommand{CommandID: seam.NewOpaqueID(), Target: waiter.JobWaiterTarget, Actor: actor})
	fields := []any{"receipt", true, "job_id", e.job.JobID, "job_attempt_id", e.job.JobAttemptID,
		"waiter_id", waiter.WaiterID, "dropped_bytes", coverage.DroppedBytes,
		"retained_bytes", coverage.RetainedBytes, "reserved_bytes", coverage.ReservedBytes}
	if err != nil {
		// Only a refusal before the writer proves nothing was written. Any
		// other error may follow a committed transfer, so the log says the
		// outcome is unknown and the waiter wait rereads the durable state.
		effect := "the move may or may not have been recorded; the durable waiter is reread before the wait decides"
		if errorCode(err) == seam.CodeJobDetachNotApplied {
			effect = "the move was refused before any write; the call stays attached"
		}
		a.Logger.Warn("foreground move for output quota failed",
			append(fields, "cause", err.Error(), "effect", effect)...)
		return true, fmt.Errorf("move foreground job %s (attempt %s, waiter %s) to the background after output quota loss (%d bytes dropped): %s: %w",
			e.job.JobID, e.job.JobAttemptID, waiter.WaiterID, coverage.DroppedBytes, effect, err)
	}
	// Only the disposition that actually put the call in the background may
	// claim it was moved. A repeat move, a job that ended first or a typed
	// refusal are nil-error successes with a different outcome, so they get a
	// neutral log that names the disposition and the same identifying fields.
	disposition := moveDisposition(admission)
	if disposition == "moved_to_background" {
		a.Logger.Info("foreground moved to background: the job's output reached its quota",
			append(fields, "disposition", disposition, "action_state", admission.Action.State)...)
	} else {
		a.Logger.Info("foreground quota move not applied",
			append(fields, "disposition", disposition, "action_state", admission.Action.State, "refusal", admission.Refusal,
				"effect", "nothing was moved; the call keeps the outcome the job already had")...)
	}
	return true, nil
}

// liveOutputCoverage reads a live execution's in-memory output coverage without
// blocking: it waits for ready, which closes once the capture is published, so
// a waiter is never blocked by a job that is still starting. ok is false while
// the job has no open capture.
func liveOutputCoverage(ctx context.Context, e *execution) (coverage seam.JobOutputCoverage, ok bool, err error) {
	if e == nil {
		return seam.JobOutputCoverage{}, false, nil
	}
	select {
	case <-e.ready:
	default:
		return seam.JobOutputCoverage{}, false, nil
	}
	if e.capture == nil {
		return seam.JobOutputCoverage{}, false, nil
	}
	coverage, err = e.capture.Snapshot(ctx)
	if err != nil {
		return seam.JobOutputCoverage{}, false, fmt.Errorf("read live output coverage for job %s: %w", e.job.JobID, err)
	}
	return coverage, true, nil
}
