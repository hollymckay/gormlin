package dag

import (
	"context"

	"github.com/jeffpierce/gormlin/internal/seam"
)

// GoalExecutionReader is the goal owner's answer for one live operation: the
// goal it was admitted under, if any.
type GoalExecutionReader interface {
	GoalExecutionForOperation(context.Context, seam.OpaqueID) (seam.GoalExecutionCaptureReply, error)
}

// SetGoalExecutionReader connects the goal owner at composition.
func (s *Store) SetGoalExecutionReader(r GoalExecutionReader) {
	s.mu.Lock()
	s.goalExecutions = r
	s.mu.Unlock()
}

// recordRunGoal stamps the goal an agent-submitted run belongs to onto the run
// itself, while the submitting operation's goal snapshot is still live. The
// snapshot is process memory and no durable fact joins an operation to a goal
// (a delegated caller's operation has no durable work-origin record), so the
// run file is the one durable home of this association.
func (s *Store) recordRunGoal(ctx context.Context, run *runDoc) error {
	s.mu.Lock()
	reader := s.goalExecutions
	s.mu.Unlock()
	if reader == nil {
		// The goal owner is connected at composition, so a missing reader is a host wiring
		// fault, not something the person or agent submitting the run can fix. The run still
		// starts (refusing it would stop real work); only its goal attribution is lost.
		s.log.Warn("DAG run created without goal attribution: the goal owner is not connected", "module", "dag", "run_id", run.RunID,
			"caller_operation_id", run.CallerOperationID, "cause", "goal_execution_reader_missing", "effect", "the run starts unattributed; no goal budget or continuation sees it")
		return nil
	}
	reply, err := reader.GoalExecutionForOperation(ctx, seam.OpaqueID(run.CallerOperationID))
	if err != nil {
		return err
	}
	if !reply.Selected {
		return nil
	}
	snap := reply.Snapshot
	run.GoalID, run.GoalRevision = snap.GoalID, snap.GoalRevision
	s.log.Info("DAG run attributed to goal", "module", "dag", "run_id", run.RunID, "goal_id", run.GoalID,
		"goal_revision", run.GoalRevision, "work_role", snap.WorkRole, "caller_operation_id", run.CallerOperationID)
	return nil
}
