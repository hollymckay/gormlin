package jobcontrol

import (
	"context"

	"github.com/jeffpierce/gormlin/internal/seam"
)

// detachGate decides, before any write, whether a move may reach the Jobs
// writer. A refusal here is known to have recorded nothing: it is returned as
// a typed JobDetachRefusal, never as an error, so a caller can tell it from a
// write whose outcome is unknown.
//
// The waiter is durable and listable before StartForeground publishes its
// execution, so a missing execution is not "nothing to fence". The durable
// waiter then decides: a transferred or terminal one is a settled decision the
// writer may replay (it cannot move or kill anything); an attached one is
// looked up again in case it was published meanwhile, and if it is still not
// live the move is refused, because a write admitted now could commit before the
// execution exists to claim and a fence arriving after it would find the claim
// unset and kill the already-moved process.
func (a *Authority) detachGate(ctx context.Context, repo seam.ForegroundJobRepository, command seam.JobDetachCommand) (*execution, seam.JobDetachRefusal) {
	e := a.lookup(command.Target.JobTarget)
	if e == nil {
		waiter, err := repo.ReadWaiter(ctx, command.Target.JobWaiterIdentity)
		if err != nil {
			a.Logger.Warn("foreground move not applied", "receipt", true, "job_id", command.Target.JobID, "command_id", command.CommandID,
				"decision", "waiter_unreadable", "cause", err.Error(), "effect", "no write was attempted; the waiter stays as it was")
			return nil, seam.JobDetachRefusedNotLive
		}
		if waiter.State != seam.JobWaiterAttached {
			return nil, ""
		}
		if e = a.lookup(command.Target.JobTarget); e == nil {
			a.Logger.Info("foreground move not applied", "receipt", true, "job_id", command.Target.JobID, "command_id", command.CommandID,
				"waiter_id", command.Target.WaiterID, "decision", "execution_not_live",
				"effect", "the waiter is attached but its execution is not published, so no write was attempted")
			return nil, seam.JobDetachRefusedNotLive
		}
	}
	if !e.allowTransfer() {
		a.Logger.Info("foreground move not applied", "receipt", true, "job_id", command.Target.JobID,
			"command_id", command.CommandID, "decision", "fast_fence_claimed",
			"effect", "the parent-cancel or deadline fence owns this execution, so it is not transferred")
		return e, seam.JobDetachRefusedFenced
	}
	return e, ""
}
