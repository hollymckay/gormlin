package dag

import (
	"context"
	"time"

	"github.com/jeffpierce/gormlin/internal/seam"
)

// StopDecision is a qualified Stop or Cancel. Cancel retains the attempt
// selected before delivery, even if the child has no origin yet.
type StopDecision struct {
	store         *Store
	command       seam.DAGTaskCommand
	attempt       seam.OpaqueID
	queuedCommand seam.OpaqueID
	finish        func()
}

// PrepareStop qualifies the caller and selects live children from one active
// envelope. Callers send the stops after this returns, then call RecordStop
// with the same decision. Neither selection nor delivery owns the run writer.
func (s *Store) PrepareStop(ctx context.Context, cmd seam.DAGTaskCommand) (StopDecision, []CancelWork, error) {
	return s.prepareStop(ctx, cmd, true)
}

func (s *Store) prepareStop(ctx context.Context, cmd seam.DAGTaskCommand, fence bool) (StopDecision, []CancelWork, error) {
	started := time.Now()
	if cmd.Action != seam.DAGActionStopRun && cmd.Action != seam.DAGActionCancel {
		return StopDecision{}, nil, invalid("action", "The DAG control must be Stop or Cancel.")
	}
	if err := validateControlStatic(cmd); err != nil {
		return StopDecision{}, nil, err
	}
	decision, targets, err := s.stopDecision(cmd, fence)
	if err != nil {
		return StopDecision{}, nil, err
	}
	s.log.Info("DAG stop targets resolved from active run", "module", "dag", "receipt", true, "run_id", cmd.RunID,
		"task_id", cmd.TaskID, "attempt_id", decision.attempt, "queued_command_id", decision.queuedCommand, "expected_attempt_id", cmd.ExpectedAttemptID,
		"action", cmd.Action, "command_id", cmd.CommandID, "live_attempts", len(targets),
		"selection", "exact_active_without_writer", "elapsed_ms", time.Since(started).Milliseconds())
	return decision, targets, nil
}

func neverStartedTask(task *taskDoc) bool {
	return task != nil && task.Current == "" && task.QueuedRetry == nil &&
		(task.State == "pending" || task.State == "ready" || task.State == "held")
}

func (s *Store) stopDecision(cmd seam.DAGTaskCommand, fence bool) (StopDecision, []CancelWork, error) {
	locks := s.locksForRun(cmd.RunID)
	locks.enrollment.Lock()
	defer locks.enrollment.Unlock()
	run, _, err := s.exactRun(cmd.RunID)
	if err != nil {
		return StopDecision{}, nil, err
	}
	if err := qualifyRunPrincipal(run.Principal, cmd.Endpoint.PrincipalID); err != nil {
		return StopDecision{}, nil, err
	}
	cmd.ExpectedAttemptID = "" // selection owns the pin, independently of the caller's hint
	decision := StopDecision{store: s, command: cmd}
	var targets []CancelWork
	if cmd.Action == seam.DAGActionCancel {
		if task := run.task(cmd.TaskID); task != nil && task.QueuedRetry != nil {
			decision.attempt, decision.queuedCommand = task.QueuedRetry.AttemptID, task.QueuedRetry.CommandID
			if fence {
				decision.finish = locks.fenceQueuedEnrollment(decision.attempt)
			}
			return decision, nil, nil
		}
		if task := run.task(cmd.TaskID); neverStartedTask(task) {
			return decision, nil, nil
		}
		task, attempt, err := s.controlTarget(run, cmd)
		if err != nil {
			return StopDecision{}, nil, err
		}
		decision.attempt = attempt.ID
		if fence && attempt.QueuedRetryCommandID != "" && attempt.AdmissionPending != nil {
			decision.finish = locks.fenceQueuedEnrollment(decision.attempt)
		}
		if target, ok := s.liveStopTarget(run, task, attempt, cmd.CommandID); ok {
			targets = append(targets, target)
		}
		return decision, targets, nil
	}
	if fence {
		decision.finish = locks.fenceQueuedEnrollment("")
	}
	for _, task := range run.Tasks {
		if target, ok := s.liveStopTarget(run, task, run.currentAttempt(task), cmd.CommandID); ok {
			targets = append(targets, target)
		}
	}
	return decision, targets, nil
}

// RecordStop saves a qualified Stop or Cancel after the caller has asked the
// live children to stop. A late child origin is handled by the saved fence.
// A recording retry uses the same decision to keep its original attempt.
func (s *Store) RecordStop(ctx context.Context, decision StopDecision) (seam.DAGMutation, error) {
	if decision.store != s {
		return seam.DAGMutation{}, invalid("stop_decision", "The qualified DAG stop decision is unavailable.")
	}
	if decision.finish != nil {
		defer decision.finish()
	}
	if decision.command.Action == seam.DAGActionStopRun {
		return s.stopRun(ctx, decision.command)
	}
	return s.recordCancel(decision)
}

// StopTargets is the target-only view. Act-first callers should use
// PrepareStop and pass its decision to RecordStop to retain the Cancel pin.
func (s *Store) StopTargets(ctx context.Context, cmd seam.DAGTaskCommand) ([]CancelWork, error) {
	if cmd.Action != seam.DAGActionStopRun && cmd.Action != seam.DAGActionCancel {
		return nil, nil
	}
	_, targets, err := s.prepareStop(ctx, cmd, false)
	return targets, err
}

func (s *Store) liveStopTarget(r *runDoc, t *taskDoc, a *attemptDoc, command seam.OpaqueID) (CancelWork, bool) {
	if a == nil || a.WorkOriginID == "" || terminalAttempt(a.State) || heldWithoutWork(r, a) {
		return CancelWork{}, false
	}
	target := CancelWork{CommandID: command, RunID: r.RunID, TaskID: t.ID, AttemptID: a.ID, WorkOriginID: a.WorkOriginID}
	// The producer is the run's own saved parent; no child-side copy is compared
	// with it. Selection already pins the exact task, attempt and origin, and the
	// conversation store checks that pin again when the stop is delivered.
	target.stopProducer = &stopTargetProducer{store: s, producer: producerIdentityForRun(r), target: target}
	return target, true
}
