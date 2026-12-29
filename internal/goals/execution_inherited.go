package goals

import (
	"fmt"
	"time"

	"github.com/jeffpierce/gormlin/internal/seam"
)

// captureInheritedGoalExecution gives a child operation its parent's goal
// attribution. The caller holds the operation's lock (CaptureGoalExecution).
func (s *Store) captureInheritedGoalExecution(request seam.GoalExecutionCapture) (seam.GoalExecutionCaptureReply, error) {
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
	if _, ok := s.childOnGoal(parent.GoalID, request.InheritedWorkOriginID); !ok {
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

// childOf finds the goal a child work origin is linked to.
func (s *Store) childOf(origin seam.OpaqueID) (childLink, bool) {
	if s.ensureAttributionIndex() != nil {
		return childLink{}, false
	}
	id, ok := s.originOwnerOf(origin)
	if !ok {
		return childLink{}, false
	}
	return s.childOnGoal(id, origin)
}

func (s *Store) childOnGoal(id, origin seam.OpaqueID) (childLink, bool) {
	job, err := s.readJob(id)
	if err != nil {
		return childLink{}, false
	}
	g, err := s.hist.selected(job, "children")
	if err != nil {
		return childLink{}, false
	}
	if idx := childIndex(g, origin); idx >= 0 {
		c := g.body.Children[idx]
		return childLink{goal: g.id(), parent: c.ParentOperationID, revision: c.GoalRevision}, true
	}
	return childLink{}, false
}
