package usage

import (
	"context"
	"errors"
	"time"

	"github.com/jeffpierce/gormlin/internal/seam"
)

type moneyPolicyCapture struct {
	summary seam.MoneyPolicySummary
	views   []seam.UsageAttemptView
	// Include every compatible candidate, not only priced/qualified rows.
	// Ambiguous identity, open, no-effect and over-bound evidence all matter
	// when the admission writer requalifies this measurement.
	candidates []reference
}

type moneyPolicyGapCount struct {
	count   int
	samples []seam.OpaqueID
}

func (s *Store) SetMoneyPolicyValuator(value func(context.Context, []seam.UsageAttemptView) (seam.UsageValuationReply, error)) {
	s.moneyValuator = value
}

func (s *Store) MoneyPolicySummary(ctx context.Context, q seam.MoneyPolicyQuery) (seam.MoneyPolicySummary, error) {
	asOf := time.Now().UTC()
	if !seam.ValidCeilingPeriod(q.Period) {
		return seam.MoneyPolicySummary{MoneyPolicyQuery: q, AsOf: asOf, ValuedSubtotal: "0", Gaps: []seam.MoneyPolicyGap{}, EstimateReferences: []seam.MoneyPolicyEstimateReference{}}, errPolicyQueryPeriod
	}
	q.RequestPolicyQuery = q.RequestPolicyQuery.InPeriod(asOf)
	captured := moneyPolicyCapture{summary: seam.MoneyPolicySummary{MoneyPolicyQuery: q, AsOf: asOf, Amount: nil, ValuedSubtotal: "0", Gaps: []seam.MoneyPolicyGap{}, EstimateReferences: []seam.MoneyPolicyEstimateReference{}}}
	if !validMoneyPolicyQuery(q) {
		return captured.summary, errors.New("money policy summary requires an exact scope, positive UTC window and valid currency")
	}
	captured, captureErr := s.captureMoneyPolicy(ctx, q, asOf)
	if captureErr != nil {
		return captured.summary, captureErr
	}
	return s.valueMoneyPolicyCapture(ctx, captured)
}

// captureMoneyPolicy reads one exact admission-window snapshot. The caller
// releases its read before handing views to the pricing authority.
func (s *Store) captureMoneyPolicy(ctx context.Context, q seam.MoneyPolicyQuery, asOf time.Time) (moneyPolicyCapture, error) {
	started := time.Now()
	out := moneyPolicyCapture{summary: seam.MoneyPolicySummary{MoneyPolicyQuery: q, AsOf: asOf.UTC(), ValuedSubtotal: "0", Gaps: []seam.MoneyPolicyGap{}, EstimateReferences: []seam.MoneyPolicyEstimateReference{}}}
	if !validMoneyPolicyQuery(q) {
		return out, errors.New("money policy summary requires an exact scope, positive UTC window and valid currency")
	}
	if err := ctx.Err(); err != nil {
		return out, err
	}
	gaps := map[string]*moneyPolicyGapCount{}
	// Only a lane priced per token has spend to measure; the scope names no
	// vendor, so each request below is checked with its own (seam.PricedPerToken).
	if !seam.MayBePricedPerToken(q.Scope.IntendedClass) {
		addMoneyPolicyGap(gaps, "not_metered_api", "")
		out.summary.Gaps = finishMoneyPolicyGaps(gaps)
		return out, nil
	}
	effectiveEnd := moneyEffectiveEnd(q, asOf)
	local := 0
	out.candidates = s.attempts.moneyRefs(q, effectiveEnd)
	rows, err := s.attempts.priceViews(ctx, out.candidates[:min(len(out.candidates), moneyPolicyCandidateLimit)])
	if err != nil {
		return out, err
	}
	if !effectiveEnd.After(q.WindowStart) {
		zero := "0"
		out.summary.Amount, out.summary.Complete = &zero, true
		return out, nil
	}
	for i, view := range rows {
		if err := ctx.Err(); err != nil {
			return out, err
		}
		id := string(view.Attribution.AttemptID)
		out.summary.ScannedAttempts++
		if id == "" && out.candidates[i].disk != nil {
			addMoneyPolicyGap(gaps, "usage_request_unreadable", out.candidates[i].disk.ID)
			continue
		}
		if view.Attribution.AttemptID == "" || view.Attribution.OperationID == "" {
			addMoneyPolicyGap(gaps, "ambiguous_attempt_identity", seam.OpaqueID(id))
			continue
		}
		if !sameScope(view.Attribution, q.Scope) {
			addMoneyPolicyGap(gaps, "attempt_scope_unqualified", seam.OpaqueID(id))
			continue
		}
		if !seam.PricedPerToken(view.Attribution.Metadata.VendorID, view.Attribution.Metadata.IntendedClass) {
			// A request run on this computer costs nothing: a known zero on its
			// lane (seam.SameLaneClass), not a gap in the measure.
			if view.Attribution.Metadata.IntendedClass == seam.BillingClassLocal {
				local++
				continue
			}
			addMoneyPolicyGap(gaps, "attempt_not_metered_api", seam.OpaqueID(id))
			continue
		}
		if view.NoEffectQualified {
			if view.EffectAt != nil {
				addMoneyPolicyGap(gaps, "no_effect_attempt_has_possible_effect", seam.OpaqueID(id))
				continue
			}
			out.summary.NoEffectAttempts++
			continue
		}
		if view.FinishedAt == nil {
			addMoneyPolicyGap(gaps, "possible_effect_attempt_open", seam.OpaqueID(id))
		}
		out.views = append(out.views, view)
	}
	if err := ctx.Err(); err != nil {
		return out, err
	}
	if len(out.candidates) > moneyPolicyCandidateLimit {
		out.summary.HasMore = true
		addMoneyPolicyGap(gaps, "candidate_bound", out.candidates[moneyPolicyCandidateLimit].attribution().AttemptID)
	}
	out.summary.Gaps = finishMoneyPolicyGaps(gaps)
	s.log.Info("usage: money policy capture", "module", "usage", "account_id", q.Scope.AccountID,
		"route_instance_id", q.Scope.RouteInstanceID, "model_binding_id", q.Scope.ModelBindingID,
		"vendor_model_id", q.Scope.VendorModelID, "execution_mode", q.Scope.ExecutionMode,
		"billing_lane_id", q.Scope.BillingLaneID, "intended_class", q.Scope.IntendedClass,
		"currency", q.Currency, "window_start", q.WindowStart, "window_end", q.WindowEnd, "period", q.Period,
		"as_of", out.summary.AsOf, "scanned_attempts", out.summary.ScannedAttempts, "candidate_views", len(out.views),
		"no_effect_attempts", out.summary.NoEffectAttempts, "local_attempts", local, "has_more", out.summary.HasMore,
		"gap_reasons", moneyPolicyGapReasons(out.summary.Gaps), "capture_duration_ms", time.Since(started).Milliseconds())
	return out, nil
}

func addMoneyPolicyGap(gaps map[string]*moneyPolicyGapCount, reason string, id seam.OpaqueID) {
	gap := gaps[reason]
	if gap == nil {
		gap = &moneyPolicyGapCount{}
		gaps[reason] = gap
	}
	if id != "" {
		gap.count++
		if len(gap.samples) < 5 {
			gap.samples = append(gap.samples, id)
		}
	}
}

func finishMoneyPolicyGaps(gaps map[string]*moneyPolicyGapCount) []seam.MoneyPolicyGap {
	return finishMoneyPolicyGapsSorted(gaps)
}

var _ seam.MoneyPolicyReader = (*Store)(nil)

// Frozen pointers identify the exact evidence observed, including candidates
// beyond the valuation bound. Requalification never rereads or prices them.
func (b *book) moneyRefs(q seam.MoneyPolicyQuery, end time.Time) []reference {
	refs := b.selectRefs(func(e *entry) bool {
		return !e.Admitted.Before(q.WindowStart) && e.Admitted.Before(end) && moneyCandidate(e.attribution(), q, end)
	}, func(st *attemptState) bool { return moneyCandidate(st.view.Attribution, q, end) })
	orderRefs(refs)
	return refs
}
