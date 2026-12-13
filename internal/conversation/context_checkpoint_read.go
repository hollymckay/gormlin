package conversation

import (
	"context"
	"errors"

	"github.com/jeffpierce/gormlin/internal/seam"
)

// LoadContextCheckpoint returns the newest checkpoint of the target's
// conversation that covers no more than the target's generation.
func (s *Store) LoadContextCheckpoint(ctx context.Context, target seam.ContextCheckpointTarget) (*seam.ContextCheckpoint, error) {
	if s == nil || s.homes == nil {
		return nil, errors.New("conversation: context checkpoint store is unavailable")
	}
	current, err := readCoordinate(ctx, target.ConversationID)
	if err != nil {
		return nil, err
	}
	return s.selectContextCheckpoint(ctx, current, target.Generation, target.OperationID)
}
