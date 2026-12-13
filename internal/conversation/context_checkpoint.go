package conversation

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/jeffpierce/gormlin/internal/contextsummary"
	"github.com/jeffpierce/gormlin/internal/seam"
)

const maxContextCheckpointSummary = contextsummary.MaxSummaryBytes

// SaveContextCheckpoint appends the checkpoint to context/checkpoints.jsonl and
// writes the compaction boundary into the conversation's transcript, where a
// read of the conversation stops (transcript_window.go).
func (s *Store) SaveContextCheckpoint(ctx context.Context, target seam.ContextCheckpointTarget, checkpoint seam.ContextCheckpoint) error {
	if s == nil || s.homes == nil {
		return errors.New("conversation: context checkpoint store is unavailable")
	}
	if err := validateContextCheckpoint(target, checkpoint); err != nil {
		return err
	}
	if err := appendCheckpoint(s.homes, checkpoint); err != nil {
		return fmt.Errorf("conversation: save context checkpoint: %w", err)
	}
	s.noteContextFloor(ctx, checkpoint)
	notifyActivityContext(ctx, string(checkpoint.ConversationID)) // the context panel reads the saved summary from the activity push
	s.log.Info("conversation: context checkpoint saved", "module", "conversation", "checkpoint_id", checkpoint.ID,
		"conversation_id", checkpoint.ConversationID, "covered_generation", checkpoint.CoveredGeneration,
		"operation_id", target.OperationID, "summary_bytes", len(checkpoint.Summary))
	return nil
}

// noteContextFloor writes the checkpoint's covered generation into the
// transcript as its context floor. A failed write is logged with its cause:
// the next read of the conversation then reads back further than it needs to.
func (s *Store) noteContextFloor(ctx context.Context, checkpoint seam.ContextCheckpoint) {
	files, err := settledFiles(s.transcriptFiles)
	if err == nil {
		err = files.appendContextFloor(ctx, string(checkpoint.ConversationID), int64(checkpoint.CoveredGeneration), string(checkpoint.ID))
	}
	if err != nil {
		s.log.Warn("conversation: context floor not written to the transcript", "module", "conversation",
			"conversation_id", checkpoint.ConversationID, "checkpoint_id", checkpoint.ID, "cause", err.Error(),
			"effect", "the next read of this conversation reads back to the previous floor")
	}
}

// validateContextCheckpoint refuses only a checkpoint with nothing in it or
// one too big for the file's line bound.
func validateContextCheckpoint(_ seam.ContextCheckpointTarget, cp seam.ContextCheckpoint) error {
	if strings.TrimSpace(cp.Summary) == "" || len(cp.Summary) > maxContextCheckpointSummary {
		return admissionProtocol("context_checkpoint_bounds", "The checkpoint summary is empty or exceeds its storage bound.")
	}
	return nil
}

var _ seam.ContextCheckpointStore = (*Store)(nil)
