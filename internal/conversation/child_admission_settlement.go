package conversation

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jeffpierce/gormlin/internal/jobfiles"
	"github.com/jeffpierce/gormlin/internal/seam"
)

func (s *Store) finishOrdinaryChildAdmission(ctx context.Context, producer *WorkProducer, child seam.ChildAdmission, enroll []seam.WorkExecutionEnroll, hook *ChildAdmissionCommitHook) (err error) {
	ctx, flush := stateNotificationScope(ctx)
	defer flush()
	defer func() {
		if err == nil {
			return
		}
		work.mu.Lock()
		_, enrolled := work.enrollments[child.WorkOriginID]
		work.mu.Unlock()
		if enrolled {
			s.log.Error("conversation.child.admission_followup_failed", "module", "conversation", "work_origin_id", child.WorkOriginID,
				"cause", err.Error(), "effect", "executable child retained; returning its accepted identity, not a false spawn failure")
			err = nil
			return
		}
		// Every fallible enrollment check precedes publication. No executable work
		// exists on this path, but linked metadata may already have been written.
		settleErr := s.retainUnenrolledChild(ctx, child.WorkOriginID, err)
		if hook != nil && hook.NotEnrolled != nil {
			cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
			settleErr = errors.Join(settleErr, hook.NotEnrolled(cleanup, child))
			cancel()
		}
		if settleErr != nil {
			s.log.Error("conversation.child.admission_settlement_incomplete", "module", "conversation", "work_origin_id", child.WorkOriginID,
				"cause", settleErr.Error(), "effect", "child was not enrolled; its retained metadata was left as written")
			err = errors.Join(err, fmt.Errorf("non-enrolled child %s settlement incomplete: %w", child.WorkOriginID, settleErr))
		}
	}()
	if hook != nil && hook.Link != nil {
		if err = hook.Link(ctx, child); err != nil {
			return err
		}
	}
	if len(enroll) > 1 {
		return admissionProtocol("child_execution_count", "A child can publish only one execution enrollment.")
	}
	var prepared *preparedWorkExecution
	if len(enroll) == 1 {
		value, prepareErr := s.prepareWorkExecution(ctx, producer, enroll[0])
		if prepareErr != nil {
			return prepareErr
		}
		prepared = &value
	}
	publish := func() error {
		if prepared == nil {
			return nil
		}
		_, publishErr := s.publishPreparedWorkExecution(ctx, *prepared)
		return publishErr
	}
	if hook != nil && hook.Activate != nil {
		return hook.Activate(ctx, child, publish)
	}
	return publish()
}

// Keep a truthful interrupted assignment for boot's existing source capture.
// Never overwrite a terminal source another owner has already retained.
func (s *Store) retainUnenrolledChild(ctx context.Context, origin seam.OpaqueID, cause error) error {
	ctx, flush := stateNotificationScope(ctx)
	defer flush()
	childJobMu.Lock()
	var notify func()
	defer func() {
		childJobMu.Unlock()
		if notify != nil {
			finishAfterStateNotifications(ctx, notify)
		}
	}()
	job, err := s.homes.Jobs.Read(string(origin))
	if err != nil {
		return err
	}
	var record childOriginRecord
	if err := json.Unmarshal(job.Body, &record); err != nil {
		return err
	}
	if len(record.Results) != 0 || job.State != jobfiles.StateRunning && job.State != jobfiles.StateHeld {
		return nil
	}
	job.State = jobfiles.StateInterrupted
	job.RecoveryPending = childRecoveryPending(job, record)
	job.Cause = "Child admission stopped before executable enrollment: " + cause.Error()
	return s.homes.Jobs.WriteDeferred(job, &notify)
}
