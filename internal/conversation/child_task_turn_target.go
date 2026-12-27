package conversation

import (
	"context"

	"github.com/jeffpierce/gormlin/internal/seam"
)

// OpenTurnConversation is the conversation the origin's next turn runs in: its
// newest conversation after any context rollover, not the one it was admitted in.
func (s *Store) OpenTurnConversation(ctx context.Context, origin seam.OpaqueID, child seam.ConversationCoordinate) (seam.OpaqueID, error) {
	target, err := openTurnTarget(ctx, origin, child)
	return target.ConversationID, err
}
