package conversation

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"

	"github.com/jeffpierce/gormlin/internal/contextsummary"
	"github.com/jeffpierce/gormlin/internal/homes"
	"github.com/jeffpierce/gormlin/internal/seam"
)

func decodeCheckpoint(raw []byte) (seam.ContextCheckpoint, error) {
	var cp seam.ContextCheckpoint
	if err := json.Unmarshal(raw, &cp); err != nil {
		return cp, fmt.Errorf("conversation: decode context checkpoint record: %w", err)
	}
	return cp, nil
}

// latestSavedCheckpoint is the newest checkpoint of conversation id that
// covers no more than through.
func latestSavedCheckpoint(ctx context.Context, l *homes.Homes, log *slog.Logger, id seam.OpaqueID, through int) (*seam.ContextCheckpoint, error) {
	var best *seam.ContextCheckpoint
	err := scanCheckpointHistory(ctx, l, log, "latest_saved", string(id), func(header checkpointHeader, raw []byte) bool {
		if header.ConversationID != id || header.CoveredGeneration > through {
			return true
		}
		cp, err := decodeCheckpoint(raw)
		if err != nil {
			return true
		}
		best = &cp
		return false
	})
	return best, err
}

// selectContextCheckpoint is the newest usable checkpoint of the conversation
// that covers no more than generation.
func (s *Store) selectContextCheckpoint(ctx context.Context, current seam.ConversationCoordinate, generation int, _ seam.OpaqueID) (*seam.ContextCheckpoint, error) {
	var best *seam.ContextCheckpoint
	err := scanCheckpointHistory(ctx, s.homes, s.log, "select", string(current.ConversationID), func(header checkpointHeader, raw []byte) bool {
		if header.ConversationID != current.ConversationID || header.CoveredGeneration > generation {
			return true
		}
		cp, err := decodeCheckpoint(raw)
		if err != nil {
			return true
		}
		if compat := contextsummary.Read(cp.Method, cp.Summary); !compat.Usable() {
			s.logCheckpointCompatibility(cp, compat)
			return true
		}
		best = &cp
		return false
	})
	return best, err
}
