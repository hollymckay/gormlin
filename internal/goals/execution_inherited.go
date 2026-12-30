package goals

import (
	"context"
	"fmt"
	"time"

	"github.com/jeffpierce/gormlin/internal/seam"
)

// captureInheritedGoalExecution gives a child operation its parent's goal
// attribution. The caller holds the operation's lock (CaptureGoalExecution).
func (s *Store) captureInheritedGoalExecution(ctx context.Context, request seam.GoalExecutionCapture) (seam.GoalExecutionCaptureReply, error) {
	if request.InheritedParentOperationID == "" || request.InheritedWorkOriginID == "" || request.WorkRole != "delegated" {
		return seam.GoalExecutionCaptureReply{}, fmt.Errorf("goals: inherited child capture needs exact parent, work origin, and delegated role")
	}
	parent, found, err := s.snapshotFor(request.InheritedParentOperationID)
	if err != nil {
		return seam.GoalExecutionCaptureReply{}, err
	}
	if !found {
		if request.ExplicitGoalID != "" {
			return seam.GoalExecutionCaptureReply{}, fmt.Errorf("goals: explicit child goal requires a parent goal snapshot")
		}
		// The parent runs under no goal, so neither does its child.
		const reason = "inherited_parent_not_goal_attributed"
		s.recordSelection(request, reason)
		return seam.GoalExecutionCaptureReply{Reason: reason}, nil
	}
	// The exact parent is known. Do not wait for unrelated goals at boot.
	if _, ok, err := s.childOnGoal(ctx, parent.GoalID, request.InheritedWorkOriginID); err != nil {
		return seam.GoalExecutionCaptureReply{}, err
	} else if !ok {
		return seam.GoalExecutionCaptureReply{}, fmt.Errorf("goals: child work origin %s is not linked to a goal", request.InheritedWorkOriginID)
	}
	// The child runs under its parent's goal snapshot.
	snapshot := parent
	snapshot.OperationID = request.OperationID
	snapshot.ConversationID = request.ConversationID
	snapshot.WorkRole = "delegated"
	snapshot.ParentOperationID = request.InheritedParentOperationID
	snapshot.WorkOriginID = request.InheritedWorkOriginID
	snapshot.CapturedAt = time.Now().UTC()
	s.ops.putSnapshot(snapshot)
	return seam.GoalExecutionCaptureReply{Selected: true, Snapshot: snapshot}, nil
}

type childLink struct {
	goal, parent seam.OpaqueID
	revision     uint64
}

func (s *Store) childOnGoal(ctx context.Context, id, origin seam.OpaqueID) (childLink, bool, error) {
	job, err := s.readJob(id)
	if err != nil {
		return childLink{}, false, err
	}
	g, err := s.selected(ctx, job, "children")
	if err != nil {
		return childLink{}, false, err
	}
	if idx := childIndex(g, origin); idx >= 0 {
		c := g.body.Children[idx]
		return childLink{goal: g.id(), parent: c.ParentOperationID, revision: c.GoalRevision}, true, nil
	}
	return childLink{}, false, nil
}
