package usage

import (
	"context"
	"errors"

	"github.com/jeffpierce/gormlin/internal/seam"
)

// RetainedOperationModelWindow returns an earlier admission's structured window,
// never counters from that admission. The caller retains the latest input usage
// and qualifies the returned window's observation provenance independently.
// "Earlier" is the operation's dispatch ordinal (seam.ContextAttemptBefore), so
// a clock step back inside one turn cannot drop its retained window.
func (s *Store) RetainedOperationModelWindow(ctx context.Context, latest seam.UsageAttribution) (*seam.UsageAttemptView, error) {
	if latest.OperationID == "" || latest.ConversationID == "" || latest.AttemptID == "" ||
		latest.SelectedRouteModel == nil || latest.AdmittedAt.IsZero() {
		return nil, errors.New("operation window scope is incomplete")
	}
	b := s.attempts
	b.mu.RLock()
	refs := b.references(b.byOperation[latest.OperationID])
	b.mu.RUnlock()
	orderRefs(refs)
	rows, _, err := b.readBatch(ctx, refs)
	if err != nil {
		return nil, err
	}
	keep := func(st *attemptState) bool {
		a := st.view.Attribution
		if a.OperationID != latest.OperationID || a.ConversationID != latest.ConversationID || a.AttemptID == latest.AttemptID ||
			!seam.MeasuresConversationContext(a.Purpose) || a.ModelWindow == nil || a.ModelWindow.InputTokenLimit <= 0 {
			return false
		}
		before, _ := seam.ContextAttemptBefore(a, latest)
		return before
	}
	states := rows[:0]
	for _, st := range rows {
		if keep(st) {
			states = append(states, st)
		}
	}
	newestContextFirst(states)
	for _, st := range states {
		view := st.view
		a := view.Attribution
		if a.SelectedRouteModel != nil && a.ModelWindow != nil &&
			seam.SameRouteModelSelection(a.SelectedRouteModel.RouteModelIntent, latest.SelectedRouteModel.RouteModelIntent) {
			_, basis := seam.ContextAttemptBefore(a, latest)
			s.log.Debug("usage: operation window request chosen", "module", "usage", "operation_id", latest.OperationID,
				"attempt_id", latest.AttemptID, "dispatch_ordinal", latest.DispatchOrdinal,
				"window_attempt_id", a.AttemptID, "window_dispatch_ordinal", a.DispatchOrdinal, "order_basis", basis)
			return &view, nil
		}
	}
	return nil, nil
}
