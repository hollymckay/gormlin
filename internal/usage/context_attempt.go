package usage

import (
	"sort"

	"github.com/jeffpierce/gormlin/internal/seam"
)

// ContextAttempt returns the attribution of one retained request, so a caller
// holding only a measurement's attempt id can order it by sequence (its
// conversation generation and dispatch ordinal) against a saved summary.
func (s *Store) ContextAttempt(id seam.OpaqueID) (seam.UsageAttribution, bool) {
	if id == "" {
		return seam.UsageAttribution{}, false
	}
	st, ok := s.attempts.get(id)
	return st.view.Attribution, ok
}

// newestContextFirst orders one conversation's requests newest first by
// sequence (seam.ContextAttemptBefore), not by admission time. The book's
// clock order is kept only among requests no sequence orders.
func newestContextFirst(states []*attemptState) {
	sort.SliceStable(states, func(i, j int) bool {
		newer, _ := seam.ContextAttemptBefore(states[j].view.Attribution, states[i].view.Attribution)
		return newer
	})
}
