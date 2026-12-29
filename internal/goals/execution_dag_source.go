package goals

import (
	"context"
	"fmt"
	"time"

	"github.com/jeffpierce/gormlin/internal/seam"
)

// captureDAGGoalExecution attributes a Jobs worker to the goal of the agent
// that started its run, when there was one. The caller holds the operation's lock (CaptureGoalExecution).
func (s *Store) captureDAGGoalExecution(ctx context.Context, request seam.GoalExecutionCapture) (seam.GoalExecutionCaptureReply, error) {
	source := request.DAGSource
	if request.WorkRole != "delegated" || source == nil || source.OperationID != request.OperationID ||
		source.WorkOriginID == "" || source.RunID == "" || source.TaskID == "" || source.AttemptID == "" || source.ParentConversationID == "" || source.ParentStandingAgentID == "" ||
		request.InheritedParentOperationID != "" || request.InheritedWorkOriginID != "" {
		return seam.GoalExecutionCaptureReply{}, fmt.Errorf("goals: qualified Jobs source is incomplete or conflicts with delegated capture")
	}
	if len(request.AmbiguousExplicitGoalIDs) > 0 {
		return seam.GoalExecutionCaptureReply{}, fmt.Errorf("goals: Jobs worker cannot merge multiple goal wake selections with inherited caller attribution")
	}
	if source.CallerOperationID == "" {
		if request.ExplicitGoalID != "" {
			return seam.GoalExecutionCaptureReply{}, fmt.Errorf("goals: explicit goal does not override a GUI Jobs source without a caller")
		}
		if source.CallerToolCallID != "" {
			return seam.GoalExecutionCaptureReply{}, fmt.Errorf("goals: GUI Jobs source has caller fields")
		}
		s.recordSelection(request, "dag_run_without_agent_caller")
		s.ops.putDAGSource(request.OperationID, *source)
		return seam.GoalExecutionCaptureReply{Reason: "dag_run_without_agent_caller"}, nil
	}
	if source.CallerToolCallID == "" {
		return seam.GoalExecutionCaptureReply{}, fmt.Errorf("goals: accepted Jobs caller tuple is incomplete")
	}
	parent, found, err := s.snapshotFor(source.CallerOperationID)
	if err != nil {
		return seam.GoalExecutionCaptureReply{}, err
	}
	if found {
		if request.ExplicitGoalID != "" && request.ExplicitGoalID != parent.GoalID {
			return seam.GoalExecutionCaptureReply{}, fmt.Errorf("goals: Jobs caller snapshot differs from the explicit goal wake")
		}
		linked, ok, err := s.linkChildToParent(ctx, source.CallerOperationID, source.WorkOriginID)
		if err != nil {
			return seam.GoalExecutionCaptureReply{}, err
		}
		if !ok {
			return seam.GoalExecutionCaptureReply{}, fmt.Errorf("goals: selected Jobs caller did not link its worker origin")
		}
		linked.OperationID, linked.ConversationID, linked.WorkRole = request.OperationID, request.ConversationID, "delegated"
		linked.ParentOperationID, linked.WorkOriginID, linked.CapturedAt = source.CallerOperationID, source.WorkOriginID, time.Now().UTC()
		s.ops.putSnapshot(linked)
		s.ops.putDAGSource(request.OperationID, *source)
		return seam.GoalExecutionCaptureReply{Selected: true, Snapshot: linked}, nil
	}
	if _, ok := s.ops.selection(source.CallerOperationID); !ok {
		// The caller's operation ended with an earlier process; the run file is the
		// durable record of what it was attributed to.
		return s.captureRestartedDAGSource(ctx, request, source)
	}
	if request.ExplicitGoalID != "" {
		return seam.GoalExecutionCaptureReply{}, fmt.Errorf("goals: explicit goal does not override a non-selected Jobs caller")
	}
	// The caller runs under no goal, so neither does its worker.
	s.recordSelection(request, "inherited_parent_not_goal_attributed")
	s.ops.putDAGSource(request.OperationID, *source)
	return seam.GoalExecutionCaptureReply{Reason: "inherited_parent_not_goal_attributed"}, nil
}

// GoalExecutionForDAGWorkOrigin resolves the selected snapshot linked to this
// exact DAG run and child work origin. A producer resource ID is a run ID,
// never a provider operation ID.
func (s *Store) GoalExecutionForDAGWorkOrigin(ctx context.Context, runID, origin seam.OpaqueID) (seam.GoalExecutionCaptureReply, error) {
	if runID == "" || origin == "" {
		return seam.GoalExecutionCaptureReply{}, fmt.Errorf("goals: exact DAG run and work origin required")
	}
	id, err := s.childOwner(ctx, origin)
	if err != nil || id == "" {
		return seam.GoalExecutionCaptureReply{}, err
	}
	child, ok, err := s.childOnGoal(ctx, id, origin)
	if err != nil || !ok {
		return seam.GoalExecutionCaptureReply{}, err
	}
	// The newest capture wins, by the order the workers' sources were put
	// (oldest first), never by CapturedAt: the clock can step back.
	var best seam.GoalExecutionSnapshot
	var bestSeq uint64
	matched := 0
	sourceOps, seqs, sawSource := s.ops.dagSourceOperations(runID, origin, child.parent)
	for i, op := range sourceOps {
		snap, found, err := s.snapshotFor(op)
		if err != nil {
			return seam.GoalExecutionCaptureReply{}, err
		}
		if !found || snap.GoalID != child.goal || snap.GoalRevision != child.revision || snap.ParentOperationID != child.parent || snap.WorkRole != "delegated" {
			continue
		}
		best, bestSeq = snap, seqs[i]
		matched++
	}
	if matched > 1 {
		s.logEvent("goal dag worker snapshot chosen", "goal_id", child.goal, "run_id", runID, "work_origin_id", origin,
			"candidates", matched, "chosen_operation_id", best.OperationID, "chosen_source_sequence", bestSeq, "ordered_by", "source_put_sequence")
	}
	if best.OperationID == "" {
		if !sawSource {
			// No worker snapshot in this process: the run was submitted before
			// a restart. The goal file's link to the origin is the durable record.
			reply, err := s.childOriginExecution(ctx, "", origin)
			if err != nil || reply.Selected {
				return reply, err
			}
		}
		return seam.GoalExecutionCaptureReply{}, fmt.Errorf("goals: linked DAG work origin has no selected worker snapshot")
	}
	return seam.GoalExecutionCaptureReply{Selected: true, Snapshot: best}, nil
}

// captureRestartedDAGSource attributes a Jobs worker whose run was submitted by
// an operation of an earlier process, so neither its snapshot nor its selection
// is in memory. The run file recorded the goal at submission: none means the
// run was never goal-attributed; a goal is re-linked at the revision the run
// recorded, exactly as the live path links it. The caller holds the operation's lock.
func (s *Store) captureRestartedDAGSource(ctx context.Context, request seam.GoalExecutionCapture, source *seam.DAGGoalSource) (seam.GoalExecutionCaptureReply, error) {
	if request.ExplicitGoalID != "" {
		return seam.GoalExecutionCaptureReply{}, fmt.Errorf("goals: explicit goal does not override a Jobs run whose caller ended with an earlier process")
	}
	if source.RunGoalID == "" {
		s.recordSelection(request, "inherited_parent_not_goal_attributed")
		s.ops.putDAGSource(request.OperationID, *source)
		s.logEvent("jobs worker goal attribution from the run file", "receipt", true, "operation_id", request.OperationID, "run_id", source.RunID,
			"caller_operation_id", source.CallerOperationID, "cause", "caller_operation_ended_with_earlier_process", "outcome", "run_not_goal_attributed")
		return seam.GoalExecutionCaptureReply{Reason: "inherited_parent_not_goal_attributed"}, nil
	}
	g, err := s.loadForUpdate(source.RunGoalID)
	if err != nil {
		return seam.GoalExecutionCaptureReply{}, err
	}
	record, ok := g.specAt(source.RunGoalRevision)
	if !ok {
		return seam.GoalExecutionCaptureReply{}, fmt.Errorf("goals: the run's goal %s has no revision %d", source.RunGoalID, source.RunGoalRevision)
	}
	if g.body.StandingAgentID != source.ParentStandingAgentID {
		return seam.GoalExecutionCaptureReply{}, fmt.Errorf("goals: the run's goal belongs to another standing agent than its Jobs parent")
	}
	if _, err = s.linkChildRecord(ctx, source.RunGoalID, childRecord{WorkOriginID: source.WorkOriginID, GoalRevision: source.RunGoalRevision, ParentOperationID: source.CallerOperationID}); err != nil {
		return seam.GoalExecutionCaptureReply{}, err
	}
	snapshot := seam.GoalExecutionSnapshot{OperationID: request.OperationID, GoalID: source.RunGoalID, GoalRevision: source.RunGoalRevision,
		PrincipalID: request.PrincipalID, StandingAgentID: g.body.StandingAgentID, ConversationID: request.ConversationID, WorkRole: "delegated",
		ParentOperationID: source.CallerOperationID, WorkOriginID: source.WorkOriginID, Spec: record.Spec, CapturedAt: time.Now().UTC()}
	s.ops.putSnapshot(snapshot)
	s.ops.putDAGSource(request.OperationID, *source)
	resolveSnapshotAuthority(g, &snapshot)
	s.logEvent("jobs worker goal attribution from the run file", "receipt", true, "operation_id", request.OperationID, "run_id", source.RunID,
		"caller_operation_id", source.CallerOperationID, "goal_id", source.RunGoalID, "goal_revision", source.RunGoalRevision,
		"cause", "caller_operation_ended_with_earlier_process", "outcome", "goal_relinked_from_run")
	return seam.GoalExecutionCaptureReply{Selected: true, Snapshot: snapshot}, nil
}
