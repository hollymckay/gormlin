package usage

import (
	"context"
	"errors"

	"github.com/jeffpierce/gormlin/internal/seam"
)

// PreviousCompletedContextAttempt reads only completed usage from the same
// conversation and logical model selection, sent before the supplied request.
// "Before" is by sequence (seam.ContextAttemptBefore), so a clock step back
// between the two admissions cannot hide the prior count from the meter.
func (s *Store) PreviousCompletedContextAttempt(ctx context.Context, latest seam.UsageAttribution) (*seam.UsageAttemptView, error) {
	if latest.ConversationID == "" || latest.AttemptID == "" || latest.AdmittedAt.IsZero() {
		return nil, errors.New("context fallback scope is incomplete")
	}
	selected := latest.SelectedRouteModel
	binding := latest.SelectedBinding
	if selected == nil && (binding.AccountID == "" || binding.RouteInstanceID == "" || binding.RouteTypeID == "" || binding.VendorModelID == "" || latest.Metadata.BillingLaneID == "") {
		return nil, errors.New("context fallback selection is incomplete")
	}
	match := func(a seam.UsageAttribution) bool {
		if a.ConversationID != latest.ConversationID || a.AttemptID == latest.AttemptID {
			return false
		}
		if before, _ := seam.ContextAttemptBefore(a, latest); !before {
			return false
		}
		if !seam.MeasuresConversationContext(a.Purpose) {
			return false
		}
		if selected != nil {
			c := a.SelectedRouteModel
			return c != nil && c.AccountID == selected.AccountID && c.RouteInstanceID == selected.RouteInstanceID &&
				c.RouteTypeID == selected.RouteTypeID && c.BillingLaneID == selected.BillingLaneID &&
				c.VendorModelID == selected.VendorModelID && c.ExecutionMode == selected.ExecutionMode &&
				c.ExplicitUnverified == selected.ExplicitUnverified
		}
		b := a.SelectedBinding
		return a.SelectedRouteModel == nil && b.AccountID == binding.AccountID && b.RouteInstanceID == binding.RouteInstanceID &&
			b.RouteTypeID == binding.RouteTypeID && b.VendorModelID == binding.VendorModelID &&
			b.ExecutionMode == binding.ExecutionMode && a.Metadata.BillingLaneID == latest.Metadata.BillingLaneID
	}
	head := s.attempts.contextHead(latest.ConversationID)
	for _, r := range head[:min(len(head), seam.ContextEstimateLookback)] {
		if !match(r.attribution()) {
			continue
		}
		if r.live != nil && (r.live.view.FinishedAt == nil || !completedInputObservation(r.live.view.LastObservation)) || r.disk != nil && !r.disk.HasInput {
			continue
		}
		states, err := s.attempts.read(ctx, []reference{r})
		if err != nil {
			return nil, err
		}
		return &states[0].view, nil
	}
	if len(head) < seam.ContextEstimateLookback {
		return nil, nil
	}
	refs := s.attempts.selectRefs(func(k segment, r location) bool {
		return k.conversation == latest.ConversationID && r.size&inputBit != 0
	}, func(st *attemptState) bool {
		v := &st.view
		return v.FinishedAt != nil && completedInputObservation(v.LastObservation) && match(v.Attribution)
	})
	refs, err := s.contextRefs(ctx, refs)
	if err != nil {
		return nil, err
	}
	kept := refs[:0]
	for _, r := range refs {
		if match(r.attribution()) {
			kept = append(kept, r)
		}
	}
	refs = kept
	if len(refs) == 0 {
		return nil, nil
	}
	states, err := s.attempts.read(ctx, refs[:1])
	if err != nil {
		return nil, err
	}
	view := states[0].view
	_, basis := seam.ContextAttemptBefore(view.Attribution, latest)
	s.log.Debug("usage: prior context request chosen", "module", "usage", "conversation_id", latest.ConversationID,
		"attempt_id", latest.AttemptID, "generation", latest.Generation, "dispatch_ordinal", latest.DispatchOrdinal,
		"prior_attempt_id", view.Attribution.AttemptID, "prior_generation", view.Attribution.Generation,
		"prior_dispatch_ordinal", view.Attribution.DispatchOrdinal, "order_basis", basis, "candidates", len(refs))
	return &view, nil
}

func completedInputObservation(o *seam.UsageObservation) bool {
	if o == nil || !o.Complete {
		return false
	}
	switch o.Scope {
	case "request_cumulative":
		return o.Counters.InputTokens != nil && *o.Counters.InputTokens >= 0
	case "thread_cumulative":
		return o.Last != nil && o.Last.InputTokens != nil && *o.Last.InputTokens >= 0
	}
	return false
}
