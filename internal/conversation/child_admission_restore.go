package conversation

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"time"

	"github.com/jeffpierce/gormlin/internal/jobfiles"
	"github.com/jeffpierce/gormlin/internal/seam"
)

// restoreChildAssignment never replaces a retained envelope. An archived
// assignment is projected only for exact recovery reads, not active roster or
// automatic pending-result delivery. wrote says what it did to the job store,
// even when a later step fails: committed once it created the assignment,
// unknown when the create failed (the envelope may have landed), else none.
func (s *Store) restoreChildAssignment(ctx context.Context, expected childOriginRecord) (wrote seam.EffectState, err error) {
	wrote = seam.EffectNone
	ctx, flush := stateNotificationScope(ctx)
	defer flush()
	started := time.Now()
	var ownerOperation, loadChildren, jobLockWait, initialRead, create, retryRead, stateLockWait time.Duration
	var created, archived bool
	step := "qualification"
	defer func() {
		outcome := "retained"
		switch {
		case err != nil:
			outcome = "failed"
		case created:
			outcome = "created"
		case archived:
			outcome = "archived"
		}
		s.noteChildPersistence(ctx, expected.Admission, "assignment", time.Since(started), childPersistenceCause(err),
			"outcome", outcome, "last_step", step, "owner_operation_ms", ownerOperation.Milliseconds(), "load_children_ms", loadChildren.Milliseconds(),
			"child_job_lock_wait_ms", jobLockWait.Milliseconds(), "initial_read_ms", initialRead.Milliseconds(),
			"create_ms", create.Milliseconds(), "retry_read_ms", retryRead.Milliseconds(), "child_state_lock_wait_ms", stateLockWait.Milliseconds())
	}()
	root, err := s.childCapturePendingRoot()
	if err != nil {
		return wrote, err
	}
	if err = checkPendingChildCaptureOrigin(root, expected.Admission.WorkOriginID); err != nil {
		return wrote, err
	}
	step = "owner_operation"
	mark := time.Now()
	finish, err := s.homes.Jobs.BeginOwnerOperation(ctx, string(expected.Admission.WorkOriginID))
	ownerOperation = time.Since(mark)
	if err != nil {
		return wrote, err
	}
	defer finish()
	step = "load_children"
	mark = time.Now()
	st, err := s.children()
	loadChildren = time.Since(mark)
	if err != nil {
		return wrote, err
	}
	step = "encode_assignment"
	body, err := json.Marshal(expected)
	if err != nil {
		return wrote, fmt.Errorf("encode retained child assignment: %w", err)
	}
	a := expected.Admission
	newJob := jobfiles.Job{ID: string(a.WorkOriginID), Kind: childJobKind, Title: expected.Command.Title,
		State: jobfiles.StateRunning, RecoveryPending: true, Owner: jobfiles.Owner{ConversationID: string(a.Source.ConversationID), StandingAgentID: string(a.Child.StandingAgentID)}, CreatedAt: a.CreatedAt, Body: body}
	mark = time.Now()
	childJobMu.Lock()
	jobLockWait = time.Since(mark)
	locked := true
	var notify func()
	defer func() {
		if locked {
			childJobMu.Unlock()
		}
		if notify != nil {
			finishAfterStateNotifications(ctx, notify)
		}
	}()
	step = "retained_read"
	mark = time.Now()
	job, archived, err := s.homes.Jobs.ReadRetained(newJob.ID)
	initialRead = time.Since(mark)
	if errors.Is(err, os.ErrNotExist) {
		if err = ctx.Err(); err == nil {
			err = s.indexChildAdmission(a)
		}
		if err == nil {
			step = "create"
			mark = time.Now()
			created, err = s.homes.Jobs.WriteIfAbsentDeferred(newJob, &notify)
			create = time.Since(mark)
			switch {
			case err != nil:
				wrote = seam.EffectUnknown
			case created:
				wrote = seam.EffectCommitted
			}
		}
		if err == nil && !created {
			step = "retained_retry_read"
			mark = time.Now()
			job, archived, err = s.homes.Jobs.ReadRetained(newJob.ID)
			retryRead = time.Since(mark)
		}
	}
	if err == nil && created {
		job = newJob
	}
	var retained childOriginRecord
	if err == nil {
		step = "validate_assignment"
		retained, err = decodeChildAssignment(job)
	}
	childJobMu.Unlock()
	locked = false
	if err != nil {
		return wrote, err
	}
	if err = ctx.Err(); err != nil {
		return wrote, err
	}
	if err = checkPendingChildCaptureOrigin(root, expected.Admission.WorkOriginID); err != nil {
		return wrote, err
	}
	step = "project_assignment"
	mark = time.Now()
	st.mu.Lock()
	stateLockWait = time.Since(mark)
	if archived {
		// One origin is never in both maps: pending result delivery skips the
		// results of a recovered (archived) origin (ReadPendingChildResults).
		if _, active := st.origins[a.WorkOriginID]; active {
			st.mu.Unlock()
			return wrote, admissionConflict("retained_child_placement_changed", "The child is archived but also still active in this process. Retry recovery.")
		}
		if _, ok := st.recoveredOrigins[a.WorkOriginID]; !ok {
			st.adoptChildRecords(&retained, true)
			st.adoptQuietRecords(&retained)
			if st.recoveredOrigins == nil {
				st.recoveredOrigins = make(map[seam.OpaqueID]childOriginRecord)
			}
			st.recoveredOrigins[a.WorkOriginID] = retained
		}
		st.mu.Unlock()
		return wrote, nil
	}
	// An assignment this process already holds is the restored one; the
	// recovery's copy is not compared with it.
	if _, ok := st.origins[a.WorkOriginID]; ok {
		st.mu.Unlock()
		return wrote, nil
	}
	retained.collapseResultRows()
	if !created && !childRecoveryPending(job, retained) {
		st.mu.Unlock()
		return wrote, nil // a historical assignment, not a new execution capability
	}
	st.adoptChildRecords(&retained, !created)
	st.adoptQuietRecords(&retained)
	st.origins[a.WorkOriginID] = retained
	st.indexGoalChildAdmission(retained.Admission)
	st.mu.Unlock()
	registerChildWorkOrigin(retained)
	recordChildWorkOrigin(retained.Admission)
	return wrote, nil
}
