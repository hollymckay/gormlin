package usage

import (
	"context"
	"math/big"
	"sort"
	"strings"

	"github.com/jeffpierce/gormlin/internal/seam"
)

const moneyPolicyValuationBatch = 200

// recordedRateSource is the rate source of an estimate read back from the cost
// a usage line recorded, not computed again from a published price.
const recordedRateSource = "recorded_usage_line"
const moneyPolicyReferenceLimit = 32

type exactMoneySum struct {
	units *big.Int
	scale int
}

func (s *Store) valueMoneyPolicyCapture(ctx context.Context, captured moneyPolicyCapture) (seam.MoneyPolicySummary, error) {
	out := captured.summary
	gaps := make(map[string]*moneyPolicyGapCount, len(out.Gaps))
	for _, gap := range out.Gaps {
		gaps[gap.Reason] = &moneyPolicyGapCount{count: gap.AttemptCount, samples: append([]seam.OpaqueID(nil), gap.SampleAttemptIDs...)}
	}
	terms, sum, err := s.rollingMoney(ctx, captured, gaps)
	if err != nil {
		return out, err
	}
	out.HasMore = len(captured.candidates) > moneyPolicyCandidateLimit
	out.ScannedAttempts = len(terms)
	refs := make([]seam.MoneyPolicyEstimateReference, 0, min(len(terms), moneyPolicyReferenceLimit))
	for _, t := range terms {
		if t.gap == "usage_request_unreadable" {
			if gaps[t.gap] == nil {
				gaps[t.gap] = &moneyPolicyGapCount{}
			}
			gaps[t.gap].count++
		} else if t.gap != "" {
			addMoneyPolicyGap(gaps, t.gap, t.id)
		}
		if t.noEffect {
			out.NoEffectAttempts++
		}
		if t.ref.EstimateID != "" {
			refs = append(refs, t.ref)
		}
		if t.amount != "" {
			out.ValuedAttempts++
		}
	}
	out.ValuedSubtotal = sum.String()
	sort.Slice(refs, func(i, j int) bool {
		if refs[i].AttemptID != refs[j].AttemptID {
			return refs[i].AttemptID < refs[j].AttemptID
		}
		if refs[i].EstimateID != refs[j].EstimateID {
			return refs[i].EstimateID < refs[j].EstimateID
		}
		return refs[i].SnapshotID < refs[j].SnapshotID
	})
	out.EstimateReferenceCount = len(refs)
	out.EstimateReferencesHasMore = out.EstimateReferenceCount > moneyPolicyReferenceLimit
	if len(refs) > moneyPolicyReferenceLimit {
		refs = append([]seam.MoneyPolicyEstimateReference(nil), refs[:moneyPolicyReferenceLimit]...)
	}
	out.EstimateReferences = refs
	out.Gaps = finishMoneyPolicyGaps(gaps)
	out.Complete = !out.HasMore && len(out.Gaps) == 0
	if out.Complete {
		amount := out.ValuedSubtotal
		out.Amount = &amount
	} else {
		out.Amount = nil
	}
	s.log.Info("usage: money policy valuation", "module", "usage", "account_id", out.Scope.AccountID,
		"route_instance_id", out.Scope.RouteInstanceID, "vendor_model_id", out.Scope.VendorModelID,
		"execution_mode", out.Scope.ExecutionMode, "billing_lane_id", out.Scope.BillingLaneID,
		"intended_class", out.Scope.IntendedClass, "currency", out.Currency,
		"window_start", out.WindowStart, "window_end", out.WindowEnd, "as_of", out.AsOf,
		"revision", out.Revision, "scanned_attempts", out.ScannedAttempts, "valued_attempts", out.ValuedAttempts,
		"no_effect_attempts", out.NoEffectAttempts, "estimate_references", out.EstimateReferenceCount,
		"estimate_references_has_more", out.EstimateReferencesHasMore, "gap_reasons", moneyPolicyGapReasons(out.Gaps),
		"complete", out.Complete, "has_more", out.HasMore)
	return out, nil
}

func moneyValuationGapReason(item seam.UsageAttemptValuation) string {
	if item.State != seam.UsageValuationUnavailable {
		return "valuation_unavailable"
	}
	switch item.Reason {
	case "exact_vendor_attribution_unavailable", "exact_billing_lane_attribution_unavailable",
		"provider_service_tier_not_observed", "provider_service_tier_unpriced",
		"local_route_has_no_published_api_cost", "intended_billing_class_unrecognized",
		"published_pricing_source_unavailable_for_provider_vendor", "accepted_route_attribution_disagrees",
		"accepted_billing_lane_disagrees", "accepted_model_route_attribution_incomplete",
		"pricing_status_unavailable", "selected_pricing_snapshot_unavailable", "pricing_estimate_unavailable":
		return "valuation_" + item.Reason
	default:
		return "valuation_unavailable"
	}
}

func (s *exactMoneySum) addSubtotal(value string) bool {
	parts := strings.SplitN(value, ".", 2)
	scale := 0
	if len(parts) == 2 {
		scale = len(parts[1])
	}
	if scale > s.scale {
		s.units.Mul(s.units, moneyPower10(scale-s.scale))
		s.scale = scale
	}
	digits := strings.ReplaceAll(value, ".", "")
	term, ok := new(big.Int).SetString(digits, 10)
	if !ok {
		return false
	}
	if scale < s.scale {
		term.Mul(term, moneyPower10(s.scale-scale))
	}
	s.units.Add(s.units, term)
	return true
}

func (s exactMoneySum) String() string {
	digits := s.units.String()
	if s.scale == 0 {
		return digits
	}
	if len(digits) <= s.scale {
		digits = strings.Repeat("0", s.scale-len(digits)+1) + digits
	}
	point := len(digits) - s.scale
	whole, fraction := digits[:point], strings.TrimRight(digits[point:], "0")
	if fraction == "" {
		return whole
	}
	return whole + "." + fraction
}

func moneyPower10(power int) *big.Int {
	return new(big.Int).Exp(big.NewInt(10), big.NewInt(int64(power)), nil)
}

func moneyPolicyGapReasons(gaps []seam.MoneyPolicyGap) []string {
	result := make([]string, 0, len(gaps))
	for _, gap := range gaps {
		result = append(result, gap.Reason)
	}
	return result
}

func finishMoneyPolicyGapsSorted(gaps map[string]*moneyPolicyGapCount) []seam.MoneyPolicyGap {
	reasons := make([]string, 0, len(gaps))
	for reason := range gaps {
		reasons = append(reasons, reason)
	}
	sort.Strings(reasons)
	result := make([]seam.MoneyPolicyGap, 0, len(reasons))
	for _, reason := range reasons {
		gap := gaps[reason]
		samples := make([]seam.OpaqueID, len(gap.samples))
		copy(samples, gap.samples)
		result = append(result, seam.MoneyPolicyGap{Reason: reason, AttemptCount: gap.count,
			SampleAttemptIDs: samples})
	}
	return result
}

// Qualification and valuation happen after the admission price probe.
// Nil states are already accounted for by immutable terms or read gaps.
func (s *Store) priceBatch(ctx context.Context, q seam.MoneyPolicyQuery, states []*attemptState, terms []*moneyTerm, gaps map[string]*moneyPolicyGapCount) error {
	var views []seam.UsageAttemptView
	var pending []*moneyTerm
	for i, st := range states {
		if st == nil {
			continue
		}
		v := &st.view
		a := v.Attribution
		t := &moneyTerm{id: a.AttemptID}
		terms[i] = t
		switch {
		case a.AttemptID == "" || a.OperationID == "":
			t.gap = "ambiguous_attempt_identity"
		case !sameScope(a, q.Scope):
			t.gap = "attempt_scope_unqualified"
		case !seam.PricedPerToken(a.Metadata.VendorID, a.Metadata.IntendedClass):
			if a.Metadata.IntendedClass != seam.BillingClassLocal {
				t.gap = "attempt_not_metered_api"
			}
		case v.NoEffectQualified:
			if v.EffectAt != nil {
				t.gap = "no_effect_attempt_has_possible_effect"
			} else {
				t.noEffect = true
			}
		default:
			if v.FinishedAt == nil {
				addMoneyPolicyGap(gaps, "possible_effect_attempt_open", t.id)
			}
			if s.moneyValuator == nil {
				t.gap = "valuation_authority_unavailable"
				continue
			}
			views = append(views, *v)
			pending = append(pending, t)
		}
	}
	if len(views) == 0 {
		return ctx.Err()
	}
	reply, err := s.moneyValuator(ctx, views)
	if err != nil {
		return err
	}
	byID := make(map[seam.OpaqueID]seam.UsageAttemptValuation, len(views))
	duplicates := map[seam.OpaqueID]bool{}
	for _, v := range reply.Attempts {
		if _, ok := byID[v.AttemptID]; ok {
			duplicates[v.AttemptID] = true
		}
		byID[v.AttemptID] = v
	}
	for _, t := range pending {
		if duplicates[t.id] {
			t.gap = "duplicate_valuation"
			continue
		}
		t.amount, t.gap = t.value(q.Currency, byID[t.id])
	}
	return ctx.Err()
}

func (t *moneyTerm) value(currency string, item seam.UsageAttemptValuation) (string, string) {
	id := t.id
	estimate := item.Estimate
	t.variable = estimate == nil || estimate.RateSource != recordedRateSource
	if item.State != seam.UsageValuationEstimated || estimate == nil {
		return "", moneyValuationGapReason(item)
	}
	// A recorded price has no snapshot: the line itself records what applied.
	snapshotKnown := estimate.SnapshotID != "" || estimate.RateSource == recordedRateSource
	if item.AttemptID != id || estimate.AttemptID != id || estimate.Kind != seam.PricingEstimatedAPI || item.Kind != seam.PricingEstimatedAPI || item.MeasurementFingerprint == "" || estimate.MeasurementFingerprint != item.MeasurementFingerprint || estimate.EstimateID == "" || !snapshotKnown {
		return "", "estimate_identity_unqualified"
	}
	t.ref = seam.MoneyPolicyEstimateReference{AttemptID: id, EstimateID: estimate.EstimateID, SnapshotID: estimate.SnapshotID, MeasurementFingerprint: item.MeasurementFingerprint}
	if estimate.Currency == nil || *estimate.Currency != currency {
		return "", "estimate_currency_mismatch"
	}
	switch estimate.Coverage {
	case "complete":
		if estimate.Amount == nil || !seam.ValidMoneyAmount(*estimate.Amount) {
			return "", "estimate_amount_unavailable"
		}
		return *estimate.Amount, ""
	case "partial":
		subtotal := estimate.ValuedSubtotal
		if subtotal == nil || !seam.ValidMoneyAmount(*subtotal) {
			return "", "partial_valuation_unavailable"
		}
		return *subtotal, "valuation_partial"
	default:
		return "", "valuation_coverage_unavailable"
	}
}
