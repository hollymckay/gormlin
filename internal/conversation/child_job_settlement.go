package conversation

import (
	"context"

	"github.com/jeffpierce/gormlin/internal/jobfiles"
	"github.com/jeffpierce/gormlin/internal/seam"
)

// settleChildJob moves a child's assignment job to its final state. The job
// stays readable after the child ends.
func (s *Store) settleChildJob(origin seam.OpaqueID, state, cause string) error {
	return s.settleChildJobContext(context.Background(), origin, state, cause)
}

func (s *Store) settleChildJobContext(ctx context.Context, origin seam.OpaqueID, state, cause string) error {
	ctx, flush := stateNotificationScope(ctx)
	defer flush()
	var notify func()
	defer func() {
		if notify != nil {
			finishAfterStateNotifications(ctx, notify)
		}
	}()
	childJobMu.Lock()
	defer childJobMu.Unlock()
	jobs := s.homes.Jobs
	job, err := jobs.Read(string(origin))
	if err != nil {
		childLog(s).Error("conversation.child.job_settle_failed", "module", "conversation", "job_id", origin, "state", state, "cause", err.Error())
		return err
	}
	if cause != "" || job.State != state {
		job.Cause = cause
	}
	job.State = state
	job.RecoveryPending, err = LegacyRecoveryPending(job)
	if err != nil {
		childLog(s).Error("conversation.child.job_settle_failed", "module", "conversation", "job_id", origin, "state", state, "cause", err.Error())
		return err
	}
	if err := jobs.WriteDeferred(job, &notify); err != nil {
		childLog(s).Error("conversation.child.job_settle_failed", "module", "conversation", "job_id", origin, "state", state, "cause", err.Error())
		return err
	}
	childLog(s).Info("conversation.child.job_settled", "module", "conversation", "job_id", origin, "state", state, "recovery_pending", job.RecoveryPending)
	return nil
}

func jobStateForOutcome(o seam.Outcome) string {
	switch o {
	case seam.OutcomeCompleted:
		return jobfiles.StateDone
	case seam.OutcomeCancelled:
		return jobfiles.StateCancelled
	case seam.OutcomeHeld:
		return jobfiles.StateHeld
	case seam.OutcomeInterrupted:
		return jobfiles.StateInterrupted
	default:
		return jobfiles.StateFailed
	}
}
