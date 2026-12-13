package conversation

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"reflect"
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
		State: jobfiles.StateRunning, Owner: jobfiles.Owner{ConversationID: string(a.Source.ConversationID), StandingAgentID: string(a.Child.StandingAgentID)}, CreatedAt: a.CreatedAt, Body: body}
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
		if job.Kind != childJobKind || json.Unmarshal(job.Body, &retained) != nil {
			err = fmt.Errorf("retained child assignment %s is unreadable or has another kind", newJob.ID)
		} else if !reflect.DeepEqual(retained.Admission, expected.Admission) || !sameChildCommand(retained, expected) ||
			(expected.Delivery != nil && !reflect.DeepEqual(retained.Delivery, expected.Delivery)) {
			err = admissionConflict("retained_child_changed", "The retained child assignment differs from the owner's exact admission.")
		} else if !created {
			if invalid := validateArchiveChildRecord(job, retained); invalid != nil {
				err = fmt.Errorf("retained child assignment %s is inconsistent: %w", newJob.ID, invalid)
			}
			if failureErr := validateRetainedChildRefusals(retained); failureErr != nil {
				err = fmt.Errorf("retained child assignment %s has inconsistent failure facts: %w", newJob.ID, failureErr)
			}
		}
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
		if _, active := st.origins[a.WorkOriginID]; active {
			st.mu.Unlock()
			return wrote, admissionConflict("retained_child_placement_changed", "The child is archived but also still active in this process. Retry recovery.")
		}
		if _, ok := st.recoveredOrigins[a.WorkOriginID]; !ok {
			if err = validateRecoveredChildCollisions(st, retained); err == nil {
				st.adoptChildRecords(&retained, false)
				st.adoptQuietRecords(&retained)
				if st.recoveredOrigins == nil {
					st.recoveredOrigins = make(map[seam.OpaqueID]childOriginRecord)
				}
				st.recoveredOrigins[a.WorkOriginID] = retained
			}
		}
		st.mu.Unlock()
		return wrote, err
	}
	if existing, ok := st.origins[a.WorkOriginID]; ok {
		st.mu.Unlock()
		if !reflect.DeepEqual(existing.Admission, expected.Admission) || !sameChildCommand(existing, expected) {
			return wrote, admissionConflict("retained_child_changed", "The live child assignment differs from its retained admission.")
		}
		return wrote, nil
	}
	st.adoptChildRecords(&retained, false)
	st.adoptQuietRecords(&retained)
	st.origins[a.WorkOriginID] = retained
	st.mu.Unlock()
	registerChildWorkOrigin(retained)
	recordChildWorkOrigin(a)
	return wrote, nil
}

func validateRecoveredChildCollisions(st *childState, rec childOriginRecord) error {
	for _, result := range rec.Results {
		if existing, ok := st.results[result.ResultID]; ok && !reflect.DeepEqual(existing, result) {
			return admissionConflict("retained_child_result_conflict", "The retained child result conflicts with another loaded result.")
		}
	}
	for _, publication := range rec.Publications {
		if existing, ok := st.published[publication.ResultID]; ok && !reflect.DeepEqual(existing, publication) {
			return admissionConflict("retained_child_publication_conflict", "The retained child publication conflicts with another loaded publication.")
		}
	}
	for _, quiet := range rec.Quiet {
		if existing, ok := st.quiet[quiet.ResultID]; ok && !reflect.DeepEqual(existing, quiet) {
			return admissionConflict("retained_child_quiet_conflict", "The retained child disposition conflicts with another loaded disposition.")
		}
	}
	for _, progress := range rec.PublicationProgress {
		if existing, ok := st.progress[progress.Publication.ResultID]; ok && !reflect.DeepEqual(existing, progress) {
			return admissionConflict("retained_child_progress_conflict", "The retained child publication progress conflicts with another loaded record.")
		}
	}
	return nil
}
