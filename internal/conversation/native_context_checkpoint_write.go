package conversation

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/jeffpierce/gormlin/internal/seam"
)

func (s *Store) SaveNativeContextCheckpoint(ctx context.Context, target seam.ContextCheckpointTarget, cp seam.NativeContextCheckpoint) error {
	if s == nil {
		return errors.New("conversation: native context checkpoint store is unavailable")
	}
	raw, err := json.Marshal(cp)
	if err != nil {
		return fmt.Errorf("conversation: encode native context checkpoint: %w", err)
	}
	if len(raw) > maxNativeContextCheckpointJSON {
		return admissionProtocol("native_context_checkpoint_bound", "The native checkpoint exceeds its storage bound.")
	}
	live.mu.Lock()
	live.checkpoints = append(live.checkpoints, cp)
	live.mu.Unlock()
	// The context panel reads this checkpoint from the conversation's activity push.
	notifyActivityContext(ctx, string(cp.ConversationID))
	s.log.Info("conversation.native_checkpoint.saved", "module", "conversation", "checkpoint_id", cp.ID,
		"conversation_id", cp.ConversationID, "head_id", cp.HeadID, "generation", cp.Generation, "operation_id", cp.CreatedByOperationID)
	return nil
}

var _ seam.NativeContextCheckpointStore = (*Store)(nil)
