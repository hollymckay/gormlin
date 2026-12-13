package conversation

import (
	"context"
	"fmt"

	"github.com/jeffpierce/gormlin/internal/seam"
)

// ReadGoalChildAttributionSource names a child's operation for the goal that
// linked it to parentOperation: the child admission saved in the child's job
// file names who started it and in which conversation, and the first admission
// of its work origin in that conversation is its operation
// (goal_attribution_durable.go). It returns identities only.
func (s *Store) ReadGoalChildAttributionSource(ctx context.Context, parentOperation, childOrigin seam.OpaqueID) (seam.GoalChildWorkSource, error) {
	if parentOperation == "" || childOrigin == "" {
		return seam.GoalChildWorkSource{}, fmt.Errorf("conversation: parent operation and child origin required")
	}
	return s.readGoalChildAttributionDurable(ctx, parentOperation, childOrigin)
}
