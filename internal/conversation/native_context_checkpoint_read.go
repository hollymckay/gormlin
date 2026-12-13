package conversation

import (
	"context"
	"errors"

	"github.com/jeffpierce/gormlin/internal/seam"
)

func (s *Store) LoadNativeContextCheckpoint(ctx context.Context, target seam.ContextCheckpointTarget, sourceReceiptID seam.OpaqueID) (*seam.NativeContextCheckpoint, error) {
	if s == nil {
		return nil, errors.New("conversation: native context checkpoint store is unavailable")
	}
	live.mu.Lock()
	// live.checkpoints is append order: the last match is the newest (order, not record times).
	var found *seam.NativeContextCheckpoint
	for i := range live.checkpoints {
		c := &live.checkpoints[i]
		if c.ConversationID == target.ConversationID && c.HeadID == target.HeadID && c.Generation == target.Generation && c.SourceReceiptID == sourceReceiptID {
			found = c
		}
	}
	var cp seam.NativeContextCheckpoint
	if found != nil {
		cp = *found
	}
	live.mu.Unlock()
	if found == nil {
		return nil, nil
	}
	return &cp, nil
}
