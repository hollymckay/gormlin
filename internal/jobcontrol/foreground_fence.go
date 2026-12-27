package jobcontrol

import (
	"log/slog"
	"time"

	"github.com/jeffpierce/gormlin/internal/seam"
)

// moveDisposition names what a move found. Every one is a success: a repeat
// (already in the background) or a job that ended first is not an error.
func moveDisposition(admission seam.JobDetachAdmission) string {
	switch {
	case admission.Refusal == seam.JobDetachRefusedMoved:
		return "already_background"
	case admission.Refusal != "":
		return string(admission.Refusal)
	case admission.Action.State == seam.JobActionCompletedBeforeDetach:
		return "already_ended"
	}
	return "moved_to_background"
}

// fenceForeground ends a foreground job whose parent was cancelled or whose time limit ran out.
// It acts first (the process group is ended before any write), then records the fence; a move to
// the background in flight makes the Jobs writer decide first. A closing owner records nothing:
// shutdown ends and settles every live job itself, and never waits on a fence.
func (a *Authority) fenceForeground(e *execution, target seam.JobWaiterIdentity, cause string) {
	repo := a.Store.(seam.ForegroundJobRepository)
	arrived := time.Now()
	skip := func(decision, effect string) {
		a.note(slog.LevelInfo, "foreground fence skipped", "receipt", true, "job_id", e.job.JobID, "waiter_id", target.WaiterID,
			"cause", cause, "decision", decision, "effect", effect)
	}
	if a.closing.Load() {
		skip("owner_closing", "shutdown ends the job and records its own intent")
		return
	}
	select {
	case <-e.done:
		skip("ended_first", "the job had already ended; nothing to stop or record")
		return
	default:
	}
	// Act first: end the process group before any write, unless a move to the
	// background is already admitted or in flight (then the Jobs writer decides
	// first, as it always did, because a moved job must keep running). The claim
	// is one-way per execution: the first transfer attempt or the first fast
	// fence wins it, exactly one fence may act while it is unclaimed, and no
	// failure or competing claim later undoes the winner.
	claimed := e.claimFastFence(cause)
	acted, killed, killMS := claimed, termPending, int64(0)
	if acted {
		e.recordMu.RLock() // Settlement waits for the record below, then reads it.
		e.cancelIntent.Store(true)
		e.launchCancel()
		started := time.Now()
		killed, _ = a.killFirst(e, seam.OpaqueID("fence:"+cause))
		killMS = time.Since(started).Milliseconds()
		a.note(slog.LevelInfo, "job stop issued", "receipt", true, "job_id", e.job.JobID, "job_attempt_id", e.job.JobAttemptID,
			"waiter_id", target.WaiterID, "cause", cause, "decision", killDecision(killed, true), "kill_ms", killMS,
			"wait_ms", started.Sub(arrived).Milliseconds())
	}
	for {
		ctx, cancel := durableContext()
		recordStart := time.Now()
		fence, err := repo.FenceForeground(ctx, target, a.Owner, cause)
		cancel()
		if acted {
			e.recordMu.RUnlock()
			acted = false
		}
		if err == nil {
			// Only the fence that won the claim releases it, and only once its own
			// durable record landed: a competing fence that wrote first must not
			// reopen moves while the winner's kill or record is still pending. After
			// the release, replay and terminal outcomes reach the Jobs writer.
			if claimed {
				e.fenceRecorded(fence.Waiter.FenceReason)
			}
			if fence.Applied && fence.Action != nil {
				a.executeCancel(seam.JobCancelAdmission{Job: fence.Job, Action: *fence.Action})
			} else if killed == termRequested {
				a.note(slog.LevelWarn, "foreground fence recorded nothing after the job was stopped", "receipt", true, "job_id", e.job.JobID,
					"waiter_id", target.WaiterID, "cause", cause, "decision", fenceDecision(cause, fence),
					"effect", "the process group was ended; the Jobs writer had already decided this job's fate")
			}
			a.note(slog.LevelInfo, "foreground lifetime fence observed", "receipt", true, "job_id", e.job.JobID,
				"waiter_id", target.WaiterID, "cause", cause, "applied", fence.Applied, "fast_fence_claimed", claimed,
				"waiter_state", fence.Waiter.State,
				"decision", fenceDecision(cause, fence), "kill_ms", killMS, "record_ms", time.Since(recordStart).Milliseconds(),
				"total_ms", time.Since(arrived).Milliseconds())
			return
		}
		a.recordError(e, "foreground_lifetime_fence", err)
		if a.closing.Load() {
			skip("owner_closing", "shutdown ends the job and records its own intent")
			return
		}
		timer := time.NewTimer(time.Second)
		select {
		case <-e.done:
			timer.Stop()
			return
		case <-timer.C:
		}
	}
}

// fenceDecision names what won: this fence, or the decision the Jobs writer
// found already recorded (a move to the background, the other fence, a
// cancel, shutdown or the job's end). A refused fence is an outcome, not a
// failure, and is never retried.
func fenceDecision(cause string, fence seam.JobForegroundFence) string {
	switch {
	case fence.Applied:
		return cause + "_first"
	case fence.Refusal != "":
		return string(fence.Refusal)
	default:
		return "already_decided"
	}
}
