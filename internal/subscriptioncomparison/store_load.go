package subscriptioncomparison

import (
	"errors"
	"fmt"
	"time"

	"github.com/jeffpierce/gormlin/internal/seam"
)

var ErrHistoryIncomplete = errors.New("subscription comparison: charge history is incomplete; a usage month file could not be read")

// The caller holds s.mu so no read or append can observe an unfinished fold.
func (s *Store) loadLocked() error {
	if s.loaded || s.log == nil {
		return nil
	}
	started := time.Now()
	var evidence []seam.SubscriptionChargeEvidence
	err := s.log.ReplayCharges(func(charge seam.SubscriptionChargeEvidence) {
		evidence = append(evidence, charge)
	})
	if err != nil {
		s.slog.Error("subscription comparison: charge load failed", "module", "subscriptioncomparison",
			"cause", err.Error(), "effect", "charge history incomplete; retried on next use")
		return fmt.Errorf("%w: %w", ErrHistoryIncomplete, err)
	}
	s.evidence, s.loaded = evidence, true
	s.slog.Info("subscription comparison: charge evidence loaded", "module", "subscriptioncomparison", "charges", len(s.evidence),
		"elapsed_ms", time.Since(started).Milliseconds(), "trigger", "first_use")
	return nil
}
