package usage

import (
	"context"
	"errors"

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
//
// Selection reads the book's frozen states and detaches only the rows the limit
// keeps: a conversation's whole history was deep-copied per read, which the
// 2026-12-27 alloc_space profile charged to routeUsageSummary through
// LatestConversationAttempt. Filter, sequence order, limit and the detached
// result are unchanged.
func (s *Store) RecentConversationAttempts(ctx context.Context, conversationID seam.OpaqueID, limit int) ([]seam.UsageAttemptView, error) {
	if conversationID == "" {
		return nil, errors.New("context conversation is required")
	}
	if limit < 1 {
		return nil, nil
	}
	states := s.attempts.matchingShared(func(st *attemptState) bool {
		a := st.view.Attribution
		return a.ConversationID == conversationID && seam.MeasuresConversationContext(a.Purpose)
	})
	// Frozen states are read-only, and the sort only reorders this read's own
	// slice. Stable sequence order is kept: same-generation, different
	// operations are still ordered by clock (ContextAttemptBefore), never by a
	// newest-only scan.
	newestContextFirst(states)
	if len(states) > limit {
		states = states[:limit]
	}
	return detachedViews(states), nil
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
	states := s.attempts.matchingShared(func(st *attemptState) bool {
		a := st.view.Attribution
		account := a.SelectedBinding.AccountID
		if a.SelectedRouteModel != nil {
			account = a.SelectedRouteModel.AccountID
		}
		return account == accountID && seam.MeasuresConversationContext(a.Purpose)
	})
	if len(states) > limit {
		states = states[:limit]
	}
	return detachedViews(states), nil
}
