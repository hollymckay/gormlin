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
	valuations := make([]seam.UsageAttemptValuation, 0, len(captured.views))
	if len(captured.views) > 0 && s.moneyValuator == nil {
		for _, view := range captured.views {
			addMoneyPolicyGap(gaps, "valuation_authority_unavailable", view.Attribution.AttemptID)
		}
	} else {
		for start := 0; start < len(captured.views); start += moneyPolicyValuationBatch {
			if err := ctx.Err(); err != nil {
				return out, err
			}
			end := start + moneyPolicyValuationBatch
			if end > len(captured.views) {
				end = len(captured.views)
			}
			reply, err := s.moneyValuator(ctx, captured.views[start:end])
			if err != nil {
				return out, err
			}
			valuations = append(valuations, reply.Attempts...)
		}
	}
	viewIDs := make(map[seam.OpaqueID]struct{}, len(captured.views))
	for _, view := range captured.views {
		viewIDs[view.Attribution.AttemptID] = struct{}{}
	}
	byID := make(map[seam.OpaqueID]seam.UsageAttemptValuation, len(valuations))
	duplicates := make(map[seam.OpaqueID]bool)
	for _, valuation := range valuations {
		if _, expected := viewIDs[valuation.AttemptID]; !expected || valuation.AttemptID == "" {
			continue
		}
		if _, exists := byID[valuation.AttemptID]; exists {
			duplicates[valuation.AttemptID] = true
		}
		byID[valuation.AttemptID] = valuation
	}
	sum := exactMoneySum{units: new(big.Int)}
	refs := make([]seam.MoneyPolicyEstimateReference, 0, len(captured.views))
	for _, view := range captured.views {
		id := view.Attribution.AttemptID
		if s.moneyValuator == nil {
			continue
		}
		if duplicates[id] {
			addMoneyPolicyGap(gaps, "duplicate_valuation", id)
			continue
		}
		item, ok := byID[id]
		if !ok || item.State != seam.UsageValuationEstimated || item.Estimate == nil {
			addMoneyPolicyGap(gaps, moneyValuationGapReason(item), id)
			continue
		}
		estimate := item.Estimate
		// A computed estimate names the price snapshot it used. One read back
		// from the cost its usage line recorded names none: that line is the
		// record of the price applied, so spend recorded before a restart counts.
		snapshotKnown := estimate.SnapshotID != "" || estimate.RateSource == recordedRateSource
		if item.AttemptID != id || estimate.AttemptID != id || estimate.Kind != seam.PricingEstimatedAPI ||
			item.Kind != seam.PricingEstimatedAPI || item.MeasurementFingerprint == "" ||
			estimate.MeasurementFingerprint != item.MeasurementFingerprint || estimate.EstimateID == "" || !snapshotKnown {
			addMoneyPolicyGap(gaps, "estimate_identity_unqualified", id)
			continue
		}
		refs = append(refs, seam.MoneyPolicyEstimateReference{AttemptID: id, EstimateID: estimate.EstimateID,
			SnapshotID: estimate.SnapshotID, MeasurementFingerprint: item.MeasurementFingerprint})
		if estimate.Currency == nil || *estimate.Currency != captured.summary.Currency {
			addMoneyPolicyGap(gaps, "estimate_currency_mismatch", id)
			continue
		}
		var amount string
		switch estimate.Coverage {
		case "complete":
			if estimate.Amount == nil || !seam.ValidMoneyAmount(*estimate.Amount) {
				addMoneyPolicyGap(gaps, "estimate_amount_unavailable", id)
				continue
			}
			amount = *estimate.Amount
		case "partial":
			subtotal := estimate.ValuedSubtotal
			if subtotal == nil && estimate.RateSource == recordedRateSource {
				// A usage line records a partly priced request's valued subtotal as its amount (costOf).
				subtotal = estimate.Amount
			}
			if subtotal == nil || !seam.ValidMoneyAmount(*subtotal) {
				addMoneyPolicyGap(gaps, "partial_valuation_unavailable", id)
				continue
			}
			amount = *subtotal
			addMoneyPolicyGap(gaps, "valuation_partial", id)
		default:
			addMoneyPolicyGap(gaps, "valuation_coverage_unavailable", id)
			continue
		}
		if !sum.Add(amount) {
			addMoneyPolicyGap(gaps, "estimate_amount_invalid", id)
			continue
		}
		out.ValuedAttempts++
	}
	if err := ctx.Err(); err != nil {
		return out, err
	}
	extra := 0
	if old := captured.prior; old != nil {
		out.ScannedAttempts += old.ScannedAttempts
		out.ValuedAttempts += old.ValuedAttempts
		out.NoEffectAttempts += old.NoEffectAttempts
		sum.addSubtotal(old.ValuedSubtotal)
		refs = append(refs, old.EstimateReferences...)
		extra = old.EstimateReferenceCount - len(old.EstimateReferences)
		for _, g := range old.Gaps {
			if gaps[g.Reason] == nil {
				gaps[g.Reason] = &moneyPolicyGapCount{}
			}
			v := gaps[g.Reason]
			v.count += g.AttemptCount
			v.samples = append(v.samples, g.SampleAttemptIDs[:min(5-len(v.samples), len(g.SampleAttemptIDs))]...)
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
	out.EstimateReferenceCount = len(refs) + extra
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

func (s *exactMoneySum) Add(value string) bool {
	if !seam.ValidMoneyAmount(value) {
		return false
	}
	return s.addSubtotal(value)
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
