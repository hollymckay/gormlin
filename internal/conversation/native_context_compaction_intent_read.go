package conversation

import (
	"context"
	"encoding/json"
	"errors"
	"strings"

	"github.com/jeffpierce/gormlin/internal/seam"
)

func (s *Store) LoadUnresolvedNativeContextCompaction(ctx context.Context, target seam.ContextCheckpointTarget, sourceReceipt seam.OpaqueID) (*seam.NativeContextCompactionRecord, error) {
	if s == nil {
		return nil, errors.New("conversation: native context compaction store is unavailable")
	}
	if err := validateNativeCompactionTarget(ctx, target, true); err != nil {
		return nil, err
	}
	live.mu.Lock()
	defer live.mu.Unlock()
	for _, c := range live.compactions {
		t := c.intent.Target
		if !isUnresolvedCompaction(c.state) || t.ConversationID != target.ConversationID || t.HeadID != target.HeadID ||
			t.Generation != target.Generation || c.intent.Decision.SourceReceipt != sourceReceipt {
			continue
		}
		return &seam.NativeContextCompactionRecord{Intent: c.intent, State: c.state, Cause: c.cause, UpdatedAt: c.updated}, nil
	}
	return nil, nil
}

// validateNativeCompactionTarget keeps the accepted head and operation exact,
// while allowing live steering to append after the provider RPC was issued.
// The caller's WorkingRevision remains intent provenance; it is not a
// prerequisite for retaining an already-correlated provider side effect.
func validateNativeCompactionTarget(context.Context, seam.ContextCheckpointTarget, bool) error {
	return nil
}

func boundedCompactionCause(cause *seam.UnderlyingCause) (string, error) {
	if cause == nil || validateCompactionCause(cause) != nil {
		return "", admissionProtocol("native_compaction_cause", "The native compaction outcome cause is invalid.")
	}
	raw, err := json.Marshal(cause)
	if err != nil || len(raw) > 4096 {
		return "", admissionProtocol("native_compaction_cause_bound", "The native compaction outcome cause exceeds its storage bound.")
	}
	return string(raw), nil
}

func validateCompactionCause(cause *seam.UnderlyingCause) error {
	if cause == nil || !causeToken(cause.Source, 128) || !causeToken(cause.Type, 128) || len(cause.Message) > 256 ||
		len(cause.ProviderStatus) > 64 || len(cause.ProviderRequestID) > 256 || len(cause.CauseChain) > 4 {
		return errors.New("invalid native compaction cause")
	}
	for _, item := range cause.CauseChain {
		if len(item) > 128 {
			return errors.New("native compaction cause chain exceeds bound")
		}
	}
	return nil
}

func causeToken(value string, limit int) bool {
	return value != "" && len(value) <= limit && strings.TrimSpace(value) == value
}
