package goals

import (
	"context"
	"fmt"

	"github.com/jeffpierce/gormlin/internal/seam"
)

// OutstandingChildJobsOf lists the command jobs one goal still awaits.
func (s *Store) OutstandingChildJobsOf(ctx context.Context, goalID seam.OpaqueID) ([]seam.JobTarget, error) {
	g, err := s.loadForUpdate(goalID)
	if err != nil {
		return nil, err
	}
	var out []seam.JobTarget
	for _, c := range g.body.Children {
		if c.Kind == childKindJob && c.State == "outstanding" {
			out = append(out, seam.JobTarget{JobID: c.WorkOriginID, JobAttemptID: c.JobAttemptID})
		}
	}
	return out, nil
}

// MarkChildCancelCause records why the goal asked a still-outstanding child to
// stop (goal_stopped, goal_completed), so the child's later "canceled" outcome
// reads with its cause. A child that already ended keeps its outcome.
func (s *Store) MarkChildCancelCause(ctx context.Context, goalID, origin seam.OpaqueID, cause string) error {
	if goalID == "" || origin == "" || cause == "" {
		return fmt.Errorf("goals: exact goal, child origin and cancel cause required")
	}
	err := s.mutate(goalID, func(g *goal) error {
		for i := range g.body.Children {
			c := &g.body.Children[i]
			if c.WorkOriginID == origin && c.State == "outstanding" && c.CancelCause != cause {
				c.CancelCause = cause
				return nil
			}
		}
		return errNothingToSave
	})
	if err == errNothingToSave {
		return nil
	}
	return err
}
