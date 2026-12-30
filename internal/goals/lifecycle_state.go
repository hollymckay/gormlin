package goals

import (
	"context"
	"fmt"

	"github.com/jeffpierce/gormlin/internal/seam"
)

// GoalLifecycleState reads a goal's current state from its file, for owners of
// work that waits while the goal is not active.
func (s *Store) GoalLifecycleState(ctx context.Context, goalID seam.OpaqueID) (seam.GoalState, error) {
	if goalID == "" {
		return "", fmt.Errorf("goals: exact goal id required")
	}
	g, err := s.loadForUpdate(goalID)
	if err != nil {
		return "", err
	}
	return g.body.State, nil
}
