package usage

import (
	"context"
	"errors"
	"sort"

	"github.com/jeffpierce/gormlin/internal/seam"
)

// LatestConversationAttempt returns the newest admitted conversation request,
// including a currently active one. Internal compaction requests remain in
// accounting but are not the conversation's user-context measurement.
func (s *Store) LatestConversationAttempt(ctx context.Context, conversationID seam.OpaqueID) (*seam.UsageAttemptView, error) {
	views, err := s.RecentConversationAttempts(ctx, conversationID, 1)
	if err != nil || len(views) == 0 {
		return nil, err
	}
	return &views[0], nil
}

// RecentConversationAttempts returns up to limit newest admitted conversation
// requests, newest first by sequence (conversation generation, then dispatch
// ordinal; a clock step back cannot reorder them), with the same filter as
// LatestConversationAttempt.
func (s *Store) RecentConversationAttempts(ctx context.Context, conversationID seam.OpaqueID, limit int) ([]seam.UsageAttemptView, error) {
	if conversationID == "" {
		return nil, errors.New("context conversation is required")
	}
	if limit < 1 {
		return nil, nil
	}
	refs := s.attempts.selectRefs(func(e *entry) bool {
		return e.Conversation == conversationID && seam.MeasuresConversationContext(e.lane.Purpose)
	}, func(st *attemptState) bool {
		a := st.view.Attribution
		return a.ConversationID == conversationID && seam.MeasuresConversationContext(a.Purpose)
	})
	orderContext(refs)
	return s.recent(ctx, refs, limit)
}

func orderContext(refs []reference) {
	orderRefs(refs)
	sort.SliceStable(refs, func(i, j int) bool {
		newer, _ := seam.ContextAttemptBefore(refs[j].attribution(), refs[i].attribution())
		return newer
	})
}
func (s *Store) recent(ctx context.Context, refs []reference, limit int) ([]seam.UsageAttemptView, error) {
	rows, gaps, err := s.attempts.readBatch(ctx, refs[:min(limit, len(refs))])
	if len(rows) == 0 && len(gaps) > 0 {
		return nil, gaps[0]
	}
	if err != nil {
		return nil, err
	}
	return views(rows), nil
}

// RecentAccountAttempts returns up to limit newest admitted requests on one
// account (any conversation), newest first, compaction requests left out.
//
// As in RecentConversationAttempts, the limit is applied to the shared frozen
// states and only the kept rows are detached for the caller.
func (s *Store) RecentAccountAttempts(ctx context.Context, accountID seam.OpaqueID, limit int) ([]seam.UsageAttemptView, error) {
	if accountID == "" {
		return nil, errors.New("account is required")
	}
	if limit < 1 {
		return nil, nil
	}
	match := func(b seam.BindingCoordinate, r *seam.RouteModelCoordinate, purpose string) bool {
		account := b.AccountID
		if r != nil {
			account = r.AccountID
		}
		return account == accountID && seam.MeasuresConversationContext(purpose)
	}
	refs := s.attempts.selectRefs(func(e *entry) bool { return match(e.lane.Binding, e.lane.Model, e.lane.Purpose) }, func(st *attemptState) bool {
		a := &st.view.Attribution
		return match(a.SelectedBinding, a.SelectedRouteModel, a.Purpose)
	})
	orderRefs(refs)
	return s.recent(ctx, refs, limit)
}
