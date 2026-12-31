package conversation

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/jeffpierce/gormlin/internal/jobfiles"
	"github.com/jeffpierce/gormlin/internal/seam"
)

// captureResultInJob saves a new observation and any safe state transition in
// one replacement. A job state that later control already changed is left as it
// is; the observation is saved either way. A replacement that fails is returned
// to the caller with its cause and nothing is kept in memory: a result is
// captured only once the job file holds it.
func (s *Store) captureResultInJob(ctx context.Context, root string, producer seam.WorkProducerIdentity, command seam.ChildResultCaptureCommand, obs seam.ChildResultObservation, hold *pendingCaptureHold) (known bool, lease *childCapturePendingLease, resultErr error) {
	if hold == nil || hold.pin == nil || !s.homes.Jobs.SameAuthority(hold.store) {
		return false, nil, pendingCaptureConflict()
	}
	ctx, flush := stateNotificationScope(ctx)
	defer flush()
	var notify func()
	defer func() {
		if notify != nil {
			finishAfterStateNotifications(ctx, notify)
		}
	}()
	// Read before childJobMu so the admission locks are never taken under it.
	// An admission that starts after this read and before the write below is
	// settled by its own captured result (captureNextJob).
	invocationLive := workInvocationPresent(obs.ChildWorkOriginID)
	childJobMu.Lock()
	defer childJobMu.Unlock()
	// A lease still held on the way out belongs to an attempt that failed or
	// panicked before the caller took it; release it.
	defer func() {
		if value := recover(); value != nil {
			if lease != nil {
				lease.release()
			}
			panic(value)
		}
		if lease != nil && resultErr != nil {
			lease.release()
		}
	}()
	for attempt := 0; ; attempt++ {
		job, archived, err := s.homes.Jobs.ReadRetained(string(obs.ChildWorkOriginID))
		if err != nil {
			return false, nil, fmt.Errorf("read child assignment for result: %w", err)
		}
		if archived {
			return false, nil, admissionConflict("child_archived_recovery", "The child assignment is archived. Unarchive it before capturing a new result.")
		}
		rec, latest, found, err := captureSettlementEvidence(job, obs)
		if err != nil {
			return false, nil, err
		}
		if found {
			// Another writer saved this result while the capture was reading.
			// The file already holds it; there is nothing to add.
			return false, nil, nil
		}
		if latest != nil && latest.ResultSequence >= obs.ResultSequence {
			return false, nil, fmt.Errorf("retained child result order changed; retry")
		}
		next, stateKnown, err := captureNextJob(job, rec, latest, obs, invocationLive)
		if err != nil {
			return false, nil, err
		}
		lease, err = reservePendingChildCapture(root, producer, command, obs, job, next, stateKnown, hold)
		if err != nil {
			return false, nil, err
		}
		matched, attempted, err := s.homes.Jobs.ReplaceActiveIfUnchangedPinned(ctx, job, next, hold.pin, &notify)
		if err != nil {
			lease.finishDetached()
			lease = nil
			if attempted {
				// The file may hold the new bytes after all. If it holds this
				// result the capture is saved; otherwise the write failed and
				// the caller gets that failure, so nothing is published from a
				// result the job file does not hold.
				if job2, _, readErr := s.homes.Jobs.ReadRetained(string(obs.ChildWorkOriginID)); readErr == nil {
					if _, _, saved, evErr := captureSettlementEvidence(job2, obs); evErr == nil && saved {
						return stateKnown, nil, nil
					}
				}
				return false, nil, fmt.Errorf("save child result %s in its job file: %w", safeLogID(obs.ResultID), err)
			}
			return false, nil, err
		}
		if matched {
			return stateKnown, lease, nil
		}
		// The retained record changed between the read and the write. Read it
		// again and capture into what is there now, instead of failing.
		lease.finishDetached()
		lease = nil
		if attempt >= 2 {
			return false, nil, journalError(seam.CodeRouteUnavailable, "child_result_job_changed", "The child assignment kept changing during result capture; retry.")
		}
	}
}

// captureNextJob builds the replacement that adds obs to the child's job file.
// It sets the job state to the result's outcome only when the file still shows
// the state that outcome follows from (a job that later control already stopped
// keeps its state) and obs is the newest result. rec and latest come from
// captureSettlementEvidence(job, obs). invocationLive reports whether a work
// invocation of this origin is admitted or being admitted.
func captureNextJob(job jobfiles.Job, rec childOriginRecord, latest *seam.ChildResultObservation, obs seam.ChildResultObservation, invocationLive bool) (jobfiles.Job, bool, error) {
	next := job
	// An admission decision describes an earlier dispatch attempt, not the
	// current child assignment. Keep the assignment's actual state and cause,
	// with one exception: a failed admission of an assignment that never ran.
	stateKnown := obs.Source.Kind == childSourceAdmission
	if stateKnown && admissionEndsUnstartedChild(job, rec, obs, invocationLive) {
		next.State = jobfiles.StateFailed
	}
	if !stateKnown {
		target := jobStateForOutcome(obs.Outcome)
		stateKnown = job.State == target
		if !stateKnown && job.Cause == "" {
			stateKnown = (latest == nil && job.State == jobfiles.StateRunning) || (latest != nil && job.State == jobStateForOutcome(latest.Outcome)) ||
				(job.State == jobfiles.StateRunning && openTurnRow(latest))
		}
		if stateKnown && (latest == nil || obs.ResultSequence > latest.ResultSequence) {
			next.State = target
		}
	}
	rec.Results = append(rec.Results, obs)
	body, err := json.Marshal(rec)
	if err != nil {
		return jobfiles.Job{}, false, fmt.Errorf("encode child result and state: %w", err)
	}
	next.Body = body
	next.RecoveryPending = childRecoveryPending(next, rec)
	return jobfiles.PrepareActiveReplacement(next), stateKnown, nil
}

// openTurnRow reports a result that left its Jobs task open: the job runs again
// while the task's next turn does (noteTaskTurnStart).
func openTurnRow(obs *seam.ChildResultObservation) bool {
	return obs != nil && obs.TaskTurn != nil && obs.TaskTurn.Open
}

// admissionEndsUnstartedChild reports whether a failed admission decision
// ends its child assignment. It does when the assignment is still running
// with no Stop cause, no invocation is live, and no earlier result set its
// state: nothing of the child ever ran, so nothing is left to finish. Without
// this the job stays running forever (2026-12-08: DAG tasks refused with
// operator_grant_missing could not be retried, ERR-DAG-HELD retry_attempt_live,
// because the retry check waits for the child job to end). Cause stays empty,
// so a later dispatch that is admitted after all still sets the state from
// its own result (the latest result is this failure, which matches).
func admissionEndsUnstartedChild(job jobfiles.Job, rec childOriginRecord, obs seam.ChildResultObservation, invocationLive bool) bool {
	return obs.Source.Kind == childSourceAdmission && obs.Outcome == seam.OutcomeFailed && job.State == jobfiles.StateRunning &&
		job.Cause == "" && !invocationLive && latestStateResult(rec.Results) == nil
}

// checkCapturedResultSettlement answers an exact replay from memory. A result
// the job file does not hold yet is written again in the background; a job
// state that later control changed is not this result's business.
func (s *Store) checkCapturedResultSettlement(obs seam.ChildResultObservation) error {
	childJobMu.Lock()
	job, _, err := s.homes.Jobs.ReadRetained(string(obs.ChildWorkOriginID))
	childJobMu.Unlock()
	if err != nil {
		return fmt.Errorf("read child result settlement: %w", err)
	}
	_, _, found, err := captureSettlementEvidence(job, obs)
	if err != nil {
		return err
	}
	if !found {
		s.persistChildResultLater(obs)
	}
	return nil
}

// captureSettlementEvidence reads the child record a capture settles into. It
// answers three questions only: the record as a capture writes it back (one
// row per result id), the latest result by sequence, and whether this result
// id is already saved. Sequence orders captured observations, not later Stops.
// A row with no result id or no ordering is skipped, never refused; two rows
// of one result id are read as the last row (collapseResultRows). A job of
// another kind and a body that does not decode are real read errors and are
// returned as such.
func captureSettlementEvidence(job jobfiles.Job, expected seam.ChildResultObservation) (childOriginRecord, *seam.ChildResultObservation, bool, error) {
	var rec childOriginRecord
	if job.Kind != childJobKind {
		return rec, nil, false, fmt.Errorf("child result capture: job %s has kind %q, not %q", job.ID, job.Kind, childJobKind)
	}
	if err := json.Unmarshal(job.Body, &rec); err != nil {
		return rec, nil, false, fmt.Errorf("child result capture: decode child assignment %s: %w", job.ID, err)
	}
	rec.collapseResultRows()
	var latest *seam.ChildResultObservation
	found := false
	for i := range rec.Results {
		obs := &rec.Results[i]
		if obs.ResultID == "" {
			continue // a row with no result id cannot name a saved result
		}
		if obs.ResultID == expected.ResultID {
			found = true
		}
		if obs.ResultSequence < 1 {
			continue // a row with no ordering cannot be the latest
		}
		if latest == nil || obs.ResultSequence > latest.ResultSequence {
			latest = obs
		}
	}
	return rec, latest, found, nil
}
