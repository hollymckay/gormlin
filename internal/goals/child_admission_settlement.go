package goals

import (
	"context"
	"fmt"
	"time"

	"github.com/jeffpierce/gormlin/internal/seam"
)

// SettleUnenrolledGoalChild retains the link as terminal, never removes it.
// The admission owner calls this when no enrollment was published. A fresh
// load under the goal writer preserves concurrent changes.
func (s *Store) SettleUnenrolledGoalChild(ctx context.Context, expected seam.GoalExecutionSnapshot, origin seam.OpaqueID) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if expected.GoalID == "" || expected.OperationID == "" || origin == "" {
		return fmt.Errorf("goals: exact parent snapshot and non-enrolled child required")
	}
	defer s.lockGoal(expected.GoalID, "settle_unenrolled_child")()
	g, err := s.loadForUpdate(expected.GoalID)
	if err != nil {
		return err
	}
	for i := range g.body.Children {
		child := &g.body.Children[i]
		if child.WorkOriginID != origin {
			continue
		}
		if child.Kind != "" || child.State != "outstanding" {
			return nil
		}
		child.State, child.ObservedAt = "interrupted", time.Now().UTC()
		if err := s.save(g); err != nil {
			return err
		}
		s.logEvent("goal child admission interrupted before enrollment", "goal_id", expected.GoalID,
			"goal_revision", expected.GoalRevision, "parent_operation_id", expected.OperationID, "work_origin_id", origin)
		return nil
	}
	// The link itself may have failed before writing anything. Absence does not
	// authorize a new child; it only means there is no goal link to settle.
	return nil
}

// ActivateGoalChild fences final executable publication against goal controls.
// The callback may publish once and must never return an error after doing so.
func (s *Store) ActivateGoalChild(ctx context.Context, expected seam.GoalExecutionSnapshot, origin seam.OpaqueID, publish func() error) error {
	if publish == nil || expected.GoalID == "" || expected.OperationID == "" || origin == "" {
		return fmt.Errorf("goals: incomplete child activation")
	}
	// The goal's lock is held across publish: a pause, stop or revision of this goal cannot land between the
	// state check and the publication. Only this goal's other writers wait for it.
	defer s.lockGoal(expected.GoalID, "activate_child")()
	if err := ctx.Err(); err != nil {
		return err
	}
	g, err := s.loadForUpdate(expected.GoalID)
	if err != nil {
		return err
	}
	if seam.GoalHoldsWork(g.body.State) {
		return refuse(seam.CodeJobConflict, "goals: goal is %s; child was not enrolled", g.body.State)
	}
	for _, child := range g.body.Children {
		if child.WorkOriginID != origin {
			continue
		}
		if child.Kind != "" || child.State != "outstanding" {
			return fmt.Errorf("goals: child link %s is %s, not an outstanding spawned child; it was not enrolled", origin, child.State)
		}
		return publish()
	}
	return fmt.Errorf("goals: child link is missing before enrollment")
}
