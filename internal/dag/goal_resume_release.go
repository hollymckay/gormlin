package dag

import (
	"context"
	"sync"

	"github.com/jeffpierce/gormlin/internal/conversation"
	"github.com/jeffpierce/gormlin/internal/seam"
)

// GoalStateReader is the goal owner's answer for a goal's lifecycle state.
type GoalStateReader interface {
	GoalLifecycleState(context.Context, seam.OpaqueID) (seam.GoalState, error)
}

// goalReaderMissingLogged remembers runs already reported for a missing goal state reader.
var goalReaderMissingLogged sync.Map

// SetGoalStateReader connects the goal owner at composition, so work held
// because its goal was not active starts when the goal is active again.
func (s *Store) SetGoalStateReader(r GoalStateReader) {
	s.mu.Lock()
	s.goalStates = r
	s.mu.Unlock()
}

// heldForGoal reports whether a task's current attempt ended held because the
// run's goal was not active, so nothing of it was sent. A cancel requested on
// the attempt keeps it held: the operator asked for it not to run.
func heldForGoal(t *taskDoc, a *attemptDoc) bool {
	return t != nil && a != nil && t.State == "held" && a.State == "held" && seam.GoalNotActiveReason(a.Reason) &&
		!a.CancelRequested && a.AdmissionPending == nil
}

// heldForGoalUnstarted reports a task that was refused admission, never had an
// attempt, because the run's goal was not active (holdReadyTask keeps the cause).
func heldForGoalUnstarted(t *taskDoc) bool {
	return t != nil && t.State == "held" && t.Current == "" && len(t.Attempts) == 0 && seam.GoalNotActiveReason(t.Reason)
}

// goalHeldTask is either kind of task held for its goal.
func goalHeldTask(r *runDoc, t *taskDoc) bool {
	return heldForGoalUnstarted(t) || heldForGoal(t, r.currentAttempt(t))
}

func goalHeldTasks(r *runDoc) []seam.OpaqueID {
	if r.StopRequested || r.GoalID == "" {
		return nil
	}
	var ids []seam.OpaqueID
	for _, t := range r.Tasks {
		if goalHeldTask(r, t) && !descendantAttempts(r, t.ID) {
			ids = append(ids, t.ID)
		}
	}
	return ids
}

// ReleaseGoalHeld starts again every task of the run that was held because its
// goal was not active, once that goal holds no work (active or blocked). All of
// them go in this one call: the executor's admission pacing does not apply, a
// task held by the goal was already admitted once. It reads only the run file
// and the goal file, so a task held before a restart starts after one as well.
// A task whose start fails is logged with its cause and the rest still start;
// the first error is returned so the pass retries at backoff.
func (s *Store) ReleaseGoalHeld(ctx context.Context, runID seam.OpaqueID) (int, error) {
	var goalID seam.OpaqueID
	var ids []seam.OpaqueID
	if err := s.read(runID, func(r *runDoc) error { goalID, ids = r.GoalID, goalHeldTasks(r); return nil }); err != nil || len(ids) == 0 {
		return 0, err
	}
	s.mu.Lock()
	reader := s.goalStates
	s.mu.Unlock()
	if reader == nil {
		// A host wiring fault (the reader is set at composition), not a condition anyone can
		// act on. The tasks stay held, which is the safe side of an unknown goal state; the
		// pass is not reported as failed, and says why once per run.
		if _, seen := goalReaderMissingLogged.LoadOrStore(runID, struct{}{}); !seen {
			s.log.Warn("DAG goal-held tasks not started: the goal owner is not connected", "module", "dag", "run_id", runID, "goal_id", goalID, "held_tasks", len(ids),
				"cause", "goal_state_reader_missing", "effect", "the tasks stay held until the goal owner is connected")
		}
		return 0, nil
	}
	state, err := reader.GoalLifecycleState(ctx, goalID)
	if err != nil {
		return 0, err
	}
	if seam.GoalHoldsWork(state) {
		s.log.Debug("DAG goal-held tasks stay held", "module", "dag", "run_id", runID, "goal_id", goalID, "goal_state", state, "held_tasks", len(ids),
			"cause", seam.CauseGoalNotActive)
		return 0, nil
	}
	producer, _, err := s.OpenWorkProducer(ctx, s.lifetime, runID)
	if err != nil {
		return 0, err
	}
	s.log.Info("DAG goal released its held tasks", "module", "dag", "receipt", true, "run_id", runID, "goal_id", goalID, "goal_state", state,
		"held_tasks", len(ids), "effect", "every task held for the goal is started again in this pass")
	released := 0
	var firstErr error
	for _, taskID := range ids {
		ok, err := s.releaseGoalHeldTask(ctx, producer, runID, taskID, goalID)
		if err != nil {
			s.log.Warn("DAG goal-held task not started again", "module", "dag", "run_id", runID, "task_id", taskID, "goal_id", goalID,
				"cause", diagnosticCause(err), "effect", "the task stays held; the pass retries at backoff")
			if firstErr == nil {
				firstErr = err
			}
			if taskAdmissionBusy(err) {
				break // another admission owns the lock; the rest would find it busy too
			}
			continue
		}
		if ok {
			released++
		}
	}
	return released, firstErr
}

// releaseGoalHeldTask re-checks the task under the admission lock and admits
// its next attempt; it reports whether one was admitted.
func (s *Store) releaseGoalHeldTask(ctx context.Context, producer *conversation.WorkProducer, runID, taskID, goalID seam.OpaqueID) (bool, error) {
	ctx, flushNotifications := conversation.StateNotificationScope(ctx)
	defer flushNotifications()
	release, err := s.tryRunAdmission(ctx, runID, true)
	if err != nil {
		return false, err
	}
	ctx, notices := beginAdmissionNotices(ctx)
	defer releaseAdmission(release, notices)
	run, err := s.admissionCopyRun(ctx, runID)
	if err != nil {
		return false, err
	}
	t := run.task(taskID)
	if run.StopRequested || run.GoalID != goalID || !goalHeldTask(run, t) || descendantAttempts(run, taskID) {
		return false, nil
	}
	source := run.currentAttempt(t)
	attempt, err := s.admitTaskLocked(ctx, producer, runID, taskID, source != nil)
	if err != nil {
		return false, err
	}
	var sourceID seam.OpaqueID
	if source != nil {
		sourceID = source.ID
	}
	s.admissionLogger(ctx).Info("DAG task started again: its goal is active", "module", "dag", "receipt", true, "run_id", runID,
		"task_id", taskID, "goal_id", goalID, "source_attempt_id", sourceID, "attempt_id", attempt.AttemptID,
		"cause", seam.CauseGoalNotActive, "effect", "a new attempt carries the work that was held while the goal was not active")
	return true, nil
}

// HasGoalHeldWork reports whether any unfinished run has a task held for its
// goal. The executor asks it to decide whether a goal change can matter.
func (s *Store) HasGoalHeldWork() bool {
	found := false
	_ = s.readAll(func(all []*runRow) error {
		for _, r := range all {
			if r.goalWait {
				found = true
				return nil
			}
		}
		return nil
	})
	return found
}

// goalHeldOnly reports whether the run waits on nothing but its goal: it has a
// task held for the goal and no other task with work in flight. Such a run is
// not running work the goal could wait for, so the goal's own Resume does not
// wait on it (the run's tasks are waiting for that Resume).
func goalHeldOnly(r *runDoc) bool {
	held := false
	for _, t := range r.Tasks {
		switch {
		case t.State == "completed" || t.State == "failed" || t.State == "cancelled":
		case goalHeldTask(r, t) || openWaitsForGoal(t):
			held = true
		case t.State == "pending" && t.Current == "":
			// waiting on a task that is held or finished; nothing runs for it
		default:
			return false
		}
	}
	return held
}
