package goals

import (
	"context"
	"fmt"
	"time"

	"github.com/jeffpierce/gormlin/internal/seam"
)

// CaptureGoalExecution selects the goal an operation runs under and remembers
// the answer for the life of the process. The goal's own state is read from its
// job file; the per-operation answer is in-process because operations are.
func (s *Store) CaptureGoalExecution(ctx context.Context, request seam.GoalExecutionCapture) (seam.GoalExecutionCaptureReply, error) {
	if request.OperationID == "" || request.StandingAgentID == "" || request.ConversationID == "" || (request.WorkRole != "primary" && request.WorkRole != "delegated") {
		return seam.GoalExecutionCaptureReply{}, fmt.Errorf("goals: exact operation, standing agent, conversation, and work role are required")
	}
	// One distinct wake goal is that goal; a singular explicit goal wins over a list.
	request.AmbiguousExplicitGoalIDs = canonicalAmbiguousGoalIDs(request.AmbiguousExplicitGoalIDs)
	if len(request.AmbiguousExplicitGoalIDs) == 1 && request.ExplicitGoalID == "" {
		request.ExplicitGoalID = request.AmbiguousExplicitGoalIDs[0]
	}
	if len(request.AmbiguousExplicitGoalIDs) == 1 || request.ExplicitGoalID != "" {
		request.AmbiguousExplicitGoalIDs = nil
	}
	// One selection per operation: captures of the same operation take turns. Captures of other operations,
	// reads, and every goal's pause, stop and resume do not wait on this; the target resolver below runs
	// holding nothing but this operation's lock.
	defer s.lockOperation(request.OperationID, "capture_goal_execution")()
	if sel, found := s.ops.selection(request.OperationID); found {
		if sel.StandingAgentID != request.StandingAgentID || sel.ConversationID != request.ConversationID ||
			sel.WorkRole != request.WorkRole || sel.ExplicitGoalID != request.ExplicitGoalID || !sameOpaqueIDs(sel.ExplicitGoalIDs, request.AmbiguousExplicitGoalIDs) {
			return seam.GoalExecutionCaptureReply{}, fmt.Errorf("goals: operation already has a different selection")
		}
		return seam.GoalExecutionCaptureReply{Reason: sel.Reason}, nil
	}
	if snapshot, found, e := s.snapshotFor(request.OperationID); e != nil {
		return seam.GoalExecutionCaptureReply{}, e
	} else if found {
		if snapshot.ConversationID != request.ConversationID || snapshot.WorkRole != request.WorkRole ||
			request.ExplicitGoalID != "" && snapshot.GoalID != request.ExplicitGoalID || len(request.AmbiguousExplicitGoalIDs) > 0 {
			return seam.GoalExecutionCaptureReply{}, fmt.Errorf("goals: operation already has a different goal snapshot")
		}
		return seam.GoalExecutionCaptureReply{Selected: true, Snapshot: snapshot}, nil
	}
	// A delegated turn records the conversation it runs in (child_conversation.go).
	if request.InheritedParentOperationID != "" || request.InheritedWorkOriginID != "" {
		return s.noteChildConversation(s.captureInheritedGoalExecution(ctx, request))
	}
	if request.DAGSource != nil {
		return s.noteChildConversation(s.captureDAGGoalExecution(ctx, request))
	}
	if len(request.AmbiguousExplicitGoalIDs) > 0 {
		s.recordSelection(request, "multiple_active_goals")
		s.logEvent("goal execution selection observed", "operation_id", request.OperationID, "outcome", "multiple_active_goals", "explicit_goal_count", len(request.AmbiguousExplicitGoalIDs))
		return seam.GoalExecutionCaptureReply{Reason: "multiple_active_goals"}, nil
	}
	// A later turn in a goal's child conversation is that goal's delegated work.
	if request.ExplicitGoalID == "" {
		if reply, handled, err := s.captureChildConversation(request); handled || err != nil {
			return reply, err
		}
	}
	goals, err := s.unfinished()
	if err != nil {
		return seam.GoalExecutionCaptureReply{}, err
	}
	var matched []*goal
	for _, g := range goals {
		b := g.body
		if b.StandingAgentID != request.StandingAgentID || b.State != seam.GoalActive ||
			(request.ExplicitGoalID != "" && g.id() != request.ExplicitGoalID) {
			continue
		}
		if s.goalStopping(g.id()) {
			// A Stop is cancelling this goal's turns before it saves; a turn starting now is not the goal's.
			s.logEvent("goal execution selection skipped a stopping goal", "operation_id", request.OperationID, "goal_id", g.id())
			continue
		}
		resolved, e := s.resolveTarget(ctx, request.PrincipalID, request.StandingAgentID, b.Original)
		if e != nil {
			s.logEvent("goal target unresolved during selection", "operation_id", request.OperationID, "goal_id", g.id(), "cause", e.Error())
			continue
		}
		if resolved.Current.ConversationID == request.ConversationID {
			matched = append(matched, g)
		}
	}
	if len(matched) != 1 {
		reason := "multiple_active_goals"
		if len(matched) == 0 {
			reason = "no_active_goal"
			if request.ExplicitGoalID != "" {
				reason = "explicit_goal_not_active_for_this_conversation"
			}
		}
		s.recordSelection(request, reason)
		s.logEvent("goal execution selection observed", "operation_id", request.OperationID, "outcome", reason, "explicit_goal", request.ExplicitGoalID != "")
		return seam.GoalExecutionCaptureReply{Reason: reason}, nil
	}
	g := matched[0]
	spec := g.body.Spec
	snapshot := seam.GoalExecutionSnapshot{OperationID: request.OperationID, GoalID: g.id(), GoalRevision: g.revision(), PrincipalID: request.PrincipalID,
		StandingAgentID: request.StandingAgentID, ConversationID: request.ConversationID, WorkRole: request.WorkRole, Spec: spec, CapturedAt: time.Now().UTC()}
	s.ops.putSnapshot(snapshot)
	s.ctl.notePrimary(snapshot)
	resolveSnapshotAuthority(g, &snapshot)
	s.logEvent("goal execution snapshot captured", "operation_id", snapshot.OperationID, "goal_id", snapshot.GoalID, "goal_revision", snapshot.GoalRevision, "work_role", snapshot.WorkRole)
	return seam.GoalExecutionCaptureReply{Selected: true, Snapshot: snapshot}, nil
}

func (s *Store) GoalExecutionForOperation(ctx context.Context, operation seam.OpaqueID) (seam.GoalExecutionCaptureReply, error) {
	if operation == "" {
		return seam.GoalExecutionCaptureReply{}, fmt.Errorf("goals: exact operation id required")
	}
	if snapshot, found, e := s.snapshotFor(operation); e != nil {
		return seam.GoalExecutionCaptureReply{}, e
	} else if found {
		return seam.GoalExecutionCaptureReply{Selected: true, Snapshot: snapshot}, nil
	}
	if sel, found := s.ops.selection(operation); found {
		return seam.GoalExecutionCaptureReply{Reason: sel.Reason}, nil
	}
	return seam.GoalExecutionCaptureReply{}, nil
}

// recordSelection remembers why an operation was not attributed to a goal.
func (s *Store) recordSelection(request seam.GoalExecutionCapture, reason string) selectionRecord {
	rec := selectionRecord{PrincipalID: request.PrincipalID, StandingAgentID: request.StandingAgentID, ConversationID: request.ConversationID,
		WorkRole: request.WorkRole, ExplicitGoalID: request.ExplicitGoalID, ExplicitGoalIDs: request.AmbiguousExplicitGoalIDs, Reason: reason}
	s.ops.putSelection(request.OperationID, rec)
	return rec
}

var _ seam.GoalExecutionSnapshotAuthority = (*Store)(nil)
