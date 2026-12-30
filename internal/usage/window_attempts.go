package usage

import (
	"context"
	"errors"
	"time"

	"github.com/jeffpierce/gormlin/internal/seam"
)

const summaryWindowAttemptLimit = 10000

func (s *Store) AttemptsInWindow(ctx context.Context, filter seam.UsageFilter, start, end time.Time) ([]seam.UsageAttemptView, error) {
	if start.IsZero() || end.IsZero() || !end.After(start) {
		return nil, errors.New("usage window attempts require a pinned window")
	}
	refs := s.windowRefs(filter, start, end)
	if len(refs) > summaryWindowAttemptLimit {
		return nil, errors.New("usage window exceeds 10000 attempts; narrow filters/window")
	}
	rows, _, err := s.attempts.readBatch(ctx, refs)
	if err != nil {
		return nil, err
	}
	sortStates(rows)
	return views(rows), ctx.Err()
}

// A file is named by finish month, but a window selects by admission. Even a
// request which straddles midnight on the last day of a month belongs here.
func (s *Store) windowRefs(filter seam.UsageFilter, start, end time.Time) []reference {
	match := func(at time.Time, conversation seam.OpaqueID, b seam.BindingCoordinate, lane string) bool {
		return !at.Before(start) && at.Before(end) && (filter.AccountID == "" || filter.AccountID == b.AccountID) && (filter.RouteInstanceID == "" || filter.RouteInstanceID == b.RouteInstanceID) && (filter.ModelBindingID == "" || filter.ModelBindingID == b.ModelBindingID) && (filter.BillingLaneID == "" || filter.BillingLaneID == lane) && (filter.ConversationID == "" || filter.ConversationID == conversation)
	}
	refs := s.attempts.selectRefs(func(k segment, r location) bool {
		return match(time.Unix(0, r.admitted), k.conversation, k.lane.Binding, k.lane.Metadata.BillingLaneID)
	}, func(st *attemptState) bool {
		a := &st.view.Attribution
		return match(a.AdmittedAt, a.ConversationID, a.SelectedBinding, a.Metadata.BillingLaneID)
	})
	return refs
}

var _ seam.UsageWindowAttemptReader = (*Store)(nil)
