package jobcontrol

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/jeffpierce/gormlin/internal/seam"
)

// rootExitGrace is how long a foreground call keeps waiting after the root
// exited with descendants still alive before it is moved to the background. It
// is longer than seam.JobPipeDrainTimeout so the root's last output and helpers
// that exit with it settle the ordinary way, and short enough that a build or a
// launched app does not hold the calling turn. A var so tests can shorten it.
var rootExitGrace = 3 * time.Second

// rootExitPoll is how often an attached foreground waiter looks at the
// in-memory root-exit fact; it reads no store.
const rootExitPoll = 250 * time.Millisecond

// rootExitNotice reads the live process's root-exit fact without blocking. The
// process is published before ready closes and never replaced after.
func (e *execution) rootExitNotice() (seam.JobRootExitNotice, bool) {
	select {
	case <-e.ready:
	default:
		return seam.JobRootExitNotice{}, false
	}
	if observer, ok := e.process.(seam.JobRootExitObserver); ok && e.process != nil {
		return observer.RootExitNotice()
	}
	return seam.JobRootExitNotice{}, false
}

// moveRootExited moves an attached foreground waiter to the background once
// the root has been gone for rootExitGrace with descendants alive. It reuses
// the operator's move-to-background transfer, so the job keeps running with no
// kill and no new outcome: the descendants stay in the job. It returns true
// when a move was attempted, whatever its result, so it is tried only once.
func (a *Authority) moveRootExited(ctx context.Context, actor seam.JobControlActor, waiter seam.JobWaiter, e *execution) bool {
	notice, ok := e.rootExitNotice()
	if !ok || time.Since(notice.RootExitedAt) < rootExitGrace {
		return false
	}
	admission, err := a.Detach(ctx, seam.JobDetachCommand{CommandID: seam.NewOpaqueID(), Target: waiter.JobWaiterTarget, Actor: actor})
	fields := []any{"receipt", true, "job_id", e.job.JobID, "job_attempt_id", e.job.JobAttemptID, "waiter_id", waiter.WaiterID,
		"condition", seam.JobRootExitedDescendantsRunning, "root_exit_code", notice.RootExitCode, "root_exited_at", notice.RootExitedAt,
		"grace_ms", rootExitGrace.Milliseconds(), "descendant_count", notice.DescendantCount, "descendants", describeDescendants(notice.Descendants)}
	if err != nil {
		a.Logger.Warn("foreground root-exit move failed", append(fields, "cause", err.Error(),
			"effect", "the call keeps waiting for the whole group, as before")...)
		return true
	}
	// Only the disposition that actually put the call in the background may claim
	// it was moved. A repeat move, a job that ended first or a typed refusal are
	// all nil-error successes with a different outcome, so they get a neutral log
	// that names the disposition and keeps the same identifying fields.
	disposition := moveDisposition(admission)
	if disposition == "moved_to_background" {
		a.Logger.Info("foreground moved to background: root exited, descendants still running",
			append(fields, "action_state", admission.Action.State, "refusal", admission.Refusal)...)
		return true
	}
	a.Logger.Info("foreground root-exit move not applied",
		append(fields, "disposition", disposition, "action_state", admission.Action.State, "refusal", admission.Refusal,
			"effect", "nothing was moved; the call keeps the outcome the job already had")...)
	return true
}

func describeDescendants(list []seam.JobDescendant) string {
	parts := make([]string, 0, len(list))
	for _, d := range list {
		name := d.Image
		if name == "" {
			name = "?"
		}
		parts = append(parts, fmt.Sprintf("%d:%s", d.PID, name))
	}
	return strings.Join(parts, ",")
}
