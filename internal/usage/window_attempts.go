package usage

import (
	"context"
	"errors"
	"time"

	"github.com/jeffpierce/gormlin/internal/seam"
)

const summaryWindowAttemptLimit = 10000

// AttemptsInWindow is an independent current read. It cannot reconstruct a
// prior summary; coherent summary/valuation joins use CaptureSummary instead.
func (s *Store) AttemptsInWindow(ctx context.Context, filter seam.UsageFilter, start, end time.Time) ([]seam.UsageAttemptView, error) {
	if start.IsZero() || end.IsZero() || !end.After(start) {
		return nil, errors.New("usage window attempts require a pinned window")
	}
	states := s.windowAttempts(filter, start, end)
	if len(states) > summaryWindowAttemptLimit {
		return nil, errors.New("usage window exceeds 10000 attempts; narrow filters/window")
	}
	return detachedViews(states), ctx.Err()
}

// windowAttempts selects the window's attempts as pointers to the book's frozen
// shared states, newest admission first. The summary reads them under the shared
// contract: do not modify a returned state or anything its view points at, and
// do not keep a pointer past the read that returned it. A read that hands views
// to a caller outside this package deep-copies them with detachedViews.
func (s *Store) windowAttempts(filter seam.UsageFilter, start, end time.Time) []*attemptState {
	return s.attempts.matchingShared(func(st *attemptState) bool {
		a := st.view.Attribution
		b := a.SelectedBinding
		return !a.AdmittedAt.Before(start) && a.AdmittedAt.Before(end) &&
			(filter.AccountID == "" || filter.AccountID == b.AccountID) &&
			(filter.RouteInstanceID == "" || filter.RouteInstanceID == b.RouteInstanceID) &&
			(filter.ModelBindingID == "" || filter.ModelBindingID == b.ModelBindingID) &&
			(filter.BillingLaneID == "" || filter.BillingLaneID == a.Metadata.BillingLaneID) &&
			(filter.ConversationID == "" || filter.ConversationID == a.ConversationID)
	})
}

var _ seam.UsageWindowAttemptReader = (*Store)(nil)
