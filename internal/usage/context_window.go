package usage

import (
	"context"
	"errors"
	"sort"
	"time"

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
	if limit <= seam.ContextEstimateLookback {
		return s.recent(ctx, s.attempts.contextHead(conversationID), limit)
	}
	refs := s.attempts.selectRefs(func(k segment, r location) bool {
		return k.conversation == conversationID && seam.MeasuresConversationContext(k.lane.Purpose)
	}, func(st *attemptState) bool {
		a := st.view.Attribution
		return a.ConversationID == conversationID && seam.MeasuresConversationContext(a.Purpose)
	})
	refs, err := s.contextRefs(ctx, refs)
	if err != nil {
		return nil, err
	}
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
	if limit <= seam.ContextEstimateLookback {
		return s.recent(ctx, s.attempts.contextHead(conversationID), limit)
	}
	refs := s.attempts.selectRefs(func(k segment, r location) bool { return match(k.lane.Binding, k.lane.Model, k.lane.Purpose) }, func(st *attemptState) bool {
		a := &st.view.Attribution
		return match(a.SelectedBinding, a.SelectedRouteModel, a.Purpose)
	})
	orderRefs(refs)
	return s.recent(ctx, refs, limit)
}

// Keep only positions and order keys for the meter's lookback, not
// decoded requests. A late replacement keeps its sequence and is live.
type contextPosition struct {
	segment
	row                 location
	id, op              seam.OpaqueID
	generation, ordinal int
}

func (p contextPosition) entry() entry {
	e := p.segment.entry(p.row)
	e.ID, e.Operation, e.Generation, e.Ordinal = p.id, p.op, p.generation, p.ordinal
	return e
}
func (p contextPosition) order() seam.UsageAttribution {
	return seam.UsageAttribution{AttemptID: p.id, OperationID: p.op, Generation: p.generation, DispatchOrdinal: p.ordinal, AdmittedAt: time.Unix(0, p.row.admitted)}
}
func (b *book) indexContext(e contextPosition) {
	if !seam.MeasuresConversationContext(e.lane.Purpose) {
		return
	}
	tail := b.contextTail[e.conversation]
	i := len(tail)
	for i > 0 {
		before, _ := seam.ContextAttemptBefore(tail[i-1].order(), e.order())
		if !before {
			break
		}
		i--
	}
	if i == seam.ContextEstimateLookback {
		return
	}
	if len(tail) < seam.ContextEstimateLookback {
		tail = append(tail, contextPosition{})
	}
	copy(tail[i+1:], tail[i:])
	tail[i] = e
	b.contextTail[e.conversation] = tail
}
func (b *book) contextHead(id seam.OpaqueID) []reference {
	b.rollDay()
	b.mu.RLock()
	defer b.mu.RUnlock()
	var refs []reference
	for _, pos := range b.contextTail[id] {
		e := pos.entry()
		if b.attempts[e.ID] == nil {
			refs = append(refs, reference{disk: &e})
		}
	}
	for _, st := range b.attempts {
		a := &st.view.Attribution
		if a.ConversationID == id && seam.MeasuresConversationContext(a.Purpose) {
			refs = append(refs, reference{live: st})
		}
	}
	orderContext(refs)
	return refs
}

// Larger history requests need the sequences outside the meter's tail.
func (s *Store) contextRefs(ctx context.Context, refs []reference) ([]reference, error) {
	rows, gaps, err := s.attempts.frozenRows(ctx, refs)
	if err != nil {
		return nil, err
	}
	if len(rows) == 0 && len(gaps) > 0 {
		return nil, gaps[0]
	}
	refs = refs[:0]
	for _, st := range rows {
		refs = append(refs, reference{live: st})
	}
	orderContext(refs)
	return refs, nil
}
