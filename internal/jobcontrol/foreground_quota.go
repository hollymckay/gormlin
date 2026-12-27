package jobcontrol

import (
	"context"
	"errors"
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
// nil capture (no output was opened) is never a quota.
//
// Return the snapshot only for observed quota loss. A nil error means no
// move was needed. Otherwise the error names what happened,
// with the job, attempt and waiter ids, and it is not a verdict. The caller
// tries the move once, rereads the durable waiter, and returns the status if
// the waiter settled (moved, ended or fenced). Only a waiter still attached
// ends the wait, with this error: after an attempted move the call never goes
// back to waiting, because a typed refusal (a cancel already requested, a fast
// fence) guarantees no later settlement.
func (a *Authority) moveForQuota(ctx context.Context, actor seam.JobControlActor, waiter seam.JobWaiter, e *execution) (*seam.JobOutputCoverage, error) {
	coverage, ok, err := liveOutputCoverage(ctx, e)
	if err != nil || !ok || !slices.Contains(coverage.LossReasons, jobOutputQuotaReason) {
		return nil, err
	}
	fields := []any{"receipt", true, "job_id", e.job.JobID, "job_attempt_id", e.job.JobAttemptID,
		"waiter_id", waiter.WaiterID, "dropped_bytes", coverage.DroppedBytes,
		"retained_bytes", coverage.RetainedBytes, "reserved_bytes", coverage.ReservedBytes}
	// Checked directly before the move claims the execution: once Detach claims
	// it, a fast fence can no longer kill before it writes, so a call whose
	// parent is already cancelled must not claim.
	if err := ctx.Err(); err != nil {
		a.Logger.Warn("foreground move for output quota not attempted", append(fields, "cause", err.Error(),
			"effect", "the call's context ended first; no transfer was claimed")...)
		return &coverage, fmt.Errorf("move foreground job %s (attempt %s, waiter %s) after output quota loss (%d bytes dropped): not attempted, context ended: %w",
			e.job.JobID, e.job.JobAttemptID, waiter.WaiterID, coverage.DroppedBytes, err)
	}
	admission, err := a.Detach(ctx, seam.JobDetachCommand{CommandID: seam.NewOpaqueID(), Target: waiter.JobWaiterTarget, Actor: actor})
	if err != nil {
		// Only a refusal before the writer proves this request wrote nothing.
		// Any other error may follow a committed transfer, so the outcome is
		// unknown until the durable waiter is reread.
		effect := "the move may or may not have been recorded; the durable waiter is reread before the wait decides"
		if errorCode(err) == seam.CodeJobDetachNotApplied {
			effect = "this request wrote nothing; the durable waiter is reread before the wait decides"
		}
		a.Logger.Warn("foreground move for output quota failed", append(fields, "cause", err.Error(), "effect", effect)...)
		return &coverage, fmt.Errorf("move foreground job %s (attempt %s, waiter %s) to the background after output quota loss (%d bytes dropped): %s: %w",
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
				"effect", "nothing was moved by this request; the durable waiter is reread before the wait decides")...)
	}
	answer := fmt.Errorf("move foreground job %s (attempt %s, waiter %s) after output quota loss (%d bytes dropped): the move was answered %q (action state %q, refusal %q)",
		e.job.JobID, e.job.JobAttemptID, waiter.WaiterID, coverage.DroppedBytes, disposition, admission.Action.State, admission.Refusal)
	if admission.Refusal == seam.JobDetachRefusedDeadline {
		// This includes a deadline claimed but not yet recorded.
		return &coverage, errors.Join(answer, context.DeadlineExceeded)
	}
	return &coverage, withQuotaFence(answer, admission.Waiter.FenceReason)
}

// A move can fail even before it reaches the gate. If the reread failed or
// still shows an unfenced attachment, the fast fence may be the only evidence
// of why the wait ended. Never infer expiry from the clock after a possible
// transfer, or substitute a pending fence for a settled waiter's own outcome.
func (e *execution) quotaFenceError(reason string, moveErr error) error {
	if reason == "" {
		e.claimMu.Lock()
		reason = e.fenceReason
		e.claimMu.Unlock()
	}
	return withQuotaFence(moveErr, reason)
}

func withQuotaFence(err error, reason string) error {
	switch reason {
	case seam.JobFenceExecutionDeadline:
		if !errors.Is(err, context.DeadlineExceeded) {
			return errors.Join(err, context.DeadlineExceeded)
		}
	case seam.JobFenceParentCancelled:
		if !errors.Is(err, context.Canceled) {
			return errors.Join(err, context.Canceled)
		}
	}
	return err
}

// A failed reread says nothing about whether the process is still running.
func (a *Authority) quotaRereadFailed(ctx context.Context, target seam.JobWaiterIdentity, read string, moveErr, readErr error) error {
	a.Logger.Warn("foreground wait ends: reread after the output quota move failed", "receipt", true, "job_id", target.JobID,
		"job_attempt_id", target.JobAttemptID, "waiter_id", target.WaiterID, "read", read,
		"move_cause", moveErr.Error(), "reread_cause", readErr.Error(), "context_error", ctx.Err(),
		"effect", "the wait ended without a current job status")
	return withForegroundContext(ctx, fmt.Errorf("foreground job %s (attempt %s, waiter %s): %s reread after the output quota move failed (%w); the move: %w",
		target.JobID, target.JobAttemptID, target.WaiterID, read, readErr, moveErr))
}

// quotaMoveUnsettled is the error when the reread after an attempted quota
// move still shows the waiter attached: the wait ends rather than resume.
func (a *Authority) quotaMoveUnsettled(ctx context.Context, target seam.JobWaiterIdentity, waiter seam.JobWaiter, moveErr error) error {
	a.Logger.Warn("foreground wait ends: the output quota move did not settle", "receipt", true, "job_id", target.JobID,
		"job_attempt_id", target.JobAttemptID, "waiter_id", target.WaiterID, "waiter_state", waiter.State, "cause", moveErr.Error(),
		"fence_reason", waiter.FenceReason, "context_error", ctx.Err(), "effect", "the wait ended with the waiter last observed attached")
	return withForegroundContext(ctx, fmt.Errorf("foreground job %s (attempt %s, waiter %s) was still attached on reread after the output quota move (waiter state %q): %w",
		target.JobID, target.JobAttemptID, target.WaiterID, waiter.State, moveErr))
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
