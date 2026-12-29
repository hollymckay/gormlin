// links_child.go owns how a goal links its child work origins: finding a child across goals, linking a child
// to a goal, and linking a child's record to its parent operation. Moved out of links.go, which keeps the
// continuation admission, usage attribution, child outcome and cancellation records.

package goals

import (
	"context"
	"fmt"
	"time"

	"github.com/jeffpierce/gormlin/internal/seam"
)

// findChild locates a child work origin across all goals.
func findChild(goals []*goal, origin seam.OpaqueID) (*goal, int) {
	for _, g := range goals {
		for i, c := range g.body.Children {
			if c.WorkOriginID == origin {
				return g, i
			}
		}
	}
	return nil, -1
}

func (s *Store) LinkGoalChildOrigin(ctx context.Context, goalID seam.OpaqueID, revision uint64, origin seam.OpaqueID) error {
	if goalID == "" || origin == "" {
		return fmt.Errorf("goals: exact goal and child work origin required")
	}
	return s.linkChild(ctx, goalID, revision, "", origin)
}

// linkChild records a child origin on its goal.
func (s *Store) linkChild(ctx context.Context, goalID seam.OpaqueID, revision uint64, parent, origin seam.OpaqueID) error {
	_, err := s.linkChildRecord(ctx, goalID, childRecord{WorkOriginID: origin, GoalRevision: revision, ParentOperationID: parent})
	return err
}

// linkChildRecord adds link as an outstanding child of the goal and reports
// whether it was added. The same link again is not a change; a link to another
// goal, parent operation, revision or kind is an error, never a relink.
//
// Which goal owns a child origin is decided across all goals, so links take turns on the link lock; the
// goal's own lock is taken only for the write. Pause, stop, resume and reads take neither.
func (s *Store) linkChildRecord(ctx context.Context, goalID seam.OpaqueID, link childRecord) (bool, error) {
	added, _, err := s.linkChildRecordRev(ctx, goalID, link, false)
	return added, err
}

// linkChildRecordRev is linkChildRecord that also reports the goal's revision. With atCurrent the link is
// recorded at the goal's revision as it is under the goal's lock (a tag follows the goal as it is when added).
func (s *Store) linkChildRecordRev(ctx context.Context, goalID seam.OpaqueID, link childRecord, atCurrent bool) (added bool, revision uint64, err error) {
	files, err := s.jobs()
	if err != nil || files == nil {
		return false, 0, fmt.Errorf("goals: child work identity authority unavailable: %v", err)
	}
	finish, err := files.BeginOwnerOperation(ctx, string(link.WorkOriginID))
	if err != nil {
		return false, 0, err
	}
	defer finish()
	s.cross.link.Lock()
	defer s.cross.link.Unlock()
	linked, err := s.checkChildOwner(ctx, goalID, link)
	if err != nil || (linked && !atCurrent) {
		return false, link.GoalRevision, err
	}
	defer s.lockGoal(goalID, "link_child")()
	g, err := s.loadForUpdate(goalID)
	if err != nil {
		return false, 0, err
	}
	revision = g.revision()
	if linked {
		return false, revision, nil
	}
	if atCurrent {
		link.GoalRevision = revision
	}
	added, err = s.linkIntoGoal(g, link)
	return added, revision, err
}

// checkChildOwner reads which goal already owns the child origin. linked is true when it is this goal (nothing
// to add); another goal is an error, never a relink. The caller holds the link lock.
func (s *Store) checkChildOwner(ctx context.Context, goalID seam.OpaqueID, link childRecord) (linked bool, err error) {
	ownerID, err := s.childOwner(ctx, link.WorkOriginID)
	if err != nil {
		return false, err
	}
	if ownerID == "" {
		return false, nil
	}
	owner, err := s.loadForUpdate(ownerID)
	if err != nil {
		if isMissingGoal(err) {
			// The goal the index named is gone, so it owns nothing.
			s.forgetOrigin(link.WorkOriginID)
			return false, nil
		}
		return false, err
	}
	_, idx := findChild([]*goal{owner}, link.WorkOriginID)
	if idx < 0 {
		s.forgetOrigin(link.WorkOriginID)
		return false, nil
	}
	if owner.id() != goalID {
		return false, fmt.Errorf("goals: child work origin already belongs to another goal")
	}
	if c := owner.body.Children[idx]; c.Kind != link.Kind || c.JobAttemptID != link.JobAttemptID {
		return false, fmt.Errorf("goals: child origin is already linked as another kind or job attempt")
	}
	return true, nil
}

// linkIntoGoal appends link to the loaded goal and saves it. The caller holds the link lock and the goal's lock.
func (s *Store) linkIntoGoal(g *goal, link childRecord) (bool, error) {
	goalID := g.id()
	if _, ok := g.specAt(link.GoalRevision); !ok {
		return false, fmt.Errorf("goals: goal %s has no revision %d", goalID, link.GoalRevision)
	}
	if seam.GoalHoldsWork(g.body.State) && !g.workedAt(link.startedAt) {
		s.logEvent("goal refused new child work", "receipt", true, "goal_id", goalID, "goal_state", g.body.State, "origin", link.WorkOriginID,
			"parent_operation_id", link.ParentOperationID, "cause", seam.CauseGoalNotActive, "effect", "not added to the goal")
		return false, seam.GoalNotActiveRefusal(goalID, g.body.State)
	}
	link.State, link.LinkedAt = "outstanding", time.Now().UTC()
	g.body.Children = append(g.body.Children, link)
	if err := s.save(g); err != nil {
		return true, err
	}
	s.noteOrigin(link.WorkOriginID, goalID)
	return true, nil
}

// LinkGoalChildOriginToParentOperation binds an admitted child work origin to the exact parent
// provider operation snapshot.
func (s *Store) LinkGoalChildOriginToParentOperation(ctx context.Context, parentOperationID, origin seam.OpaqueID) (seam.GoalExecutionSnapshot, bool, error) {
	if parentOperationID == "" || origin == "" {
		return seam.GoalExecutionSnapshot{}, false, fmt.Errorf("goals: exact parent operation and child origin required")
	}
	return s.linkChildToParent(ctx, parentOperationID, origin)
}

func (s *Store) linkChildToParent(ctx context.Context, parentOperationID, origin seam.OpaqueID) (seam.GoalExecutionSnapshot, bool, error) {
	parent, found, _, err := s.linkRecordToParent(ctx, parentOperationID, childRecord{WorkOriginID: origin})
	return parent, found, err
}

// linkRecordToParent links a child to the goal of the exact parent operation
// snapshot. It reports the snapshot, whether the parent runs under a goal, and
// whether this call added the link. It takes the link and goal locks itself (linkChildRecord).
func (s *Store) linkRecordToParent(ctx context.Context, parentOperationID seam.OpaqueID, link childRecord) (seam.GoalExecutionSnapshot, bool, bool, error) {
	parent, found, err := s.snapshotFor(parentOperationID)
	if err != nil {
		return seam.GoalExecutionSnapshot{}, false, false, err
	}
	if !found {
		if _, selected := s.ops.selection(parentOperationID); selected {
			return seam.GoalExecutionSnapshot{}, false, false, nil
		}
		return seam.GoalExecutionSnapshot{}, false, false, fmt.Errorf("goals: parent operation %s has no goal selection result", parentOperationID)
	}
	if parent.WorkRole != "primary" && parent.WorkRole != "delegated" {
		return seam.GoalExecutionSnapshot{}, false, false, fmt.Errorf("goals: parent snapshot has unsupported work role")
	}
	link.GoalRevision, link.ParentOperationID = parent.GoalRevision, parentOperationID
	added, err := s.linkChildRecord(ctx, parent.GoalID, link)
	if err != nil {
		return seam.GoalExecutionSnapshot{}, false, false, err
	}
	return parent, true, added, nil
}
