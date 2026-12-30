package bridge

import (
	"github.com/jeffpierce/gormlin/internal/seam"
)

// usageAttemptValue is one attempt's published-price outcome. It is computed
// once and applied identically to its model row and to every summary group
// the attempt belongs to, so the rows can never disagree.
type usageAttemptValue struct {
	priced    bool // a matching estimated valuation exists
	partial   bool // the estimate omits categories; amount is its valued subtotal
	estimated bool // counters are the host estimate; priced, counted apart from partial
	amount    string
	currency  string
	reasons   []string
}

// valueUsageAttempt classifies one captured attempt. eligible is false for
// no-effect attempts and lanes without a published-price meaning (local).
func valueUsageAttempt(view seam.UsageAttemptView, values map[seam.OpaqueID]seam.UsageAttemptValuation) (usageModelKey, string, usageAttemptValue, bool) {
	if view.NoEffectQualified {
		return usageModelKey{}, "", usageAttemptValue{}, false
	}
	class := view.Attribution.Metadata.IntendedClass
	pricingVendor, supported := seam.PricingSourceVendorID(view.Attribution.Metadata.VendorID)
	ollama := supported && pricingVendor == "ollama"
	kind := ""
	switch class {
	case "metered-api":
		kind = seam.PricingEstimatedAPI
	case "subscription":
		if ollama {
			kind = seam.PricingEstimatedAPI
		} else {
			kind = seam.PricingAPIEquivalent
		}
	case "local":
		if !ollama {
			return usageModelKey{}, "", usageAttemptValue{}, false
		}
		kind = seam.PricingEstimatedAPI
	default:
		return usageModelKey{}, "", usageAttemptValue{}, false
	}
	model := view.Attribution.SelectedBinding.VendorModelID
	vendor := view.Attribution.Metadata.VendorID
	account, route := view.Attribution.SelectedBinding.AccountID, view.Attribution.SelectedBinding.RouteInstanceID
	tier := ""
	if view.LastObservation != nil {
		tier = view.LastObservation.ObservedServiceTier
	}
	if selected := view.Attribution.SelectedRouteModel; selected != nil {
		model, account, route = selected.VendorModelID, selected.AccountID, selected.RouteInstanceID
	}
	// The valuation is keyed by this attempt's id; it is this attempt's estimate.
	item, found := values[view.Attribution.AttemptID]
	estimate := item.Estimate
	currency, displayName := "", ""
	if found && estimate != nil {
		currency, displayName, tier = valueOf(estimate.Currency), estimate.ModelDisplayName, estimate.ServiceTier
	}
	key := usageModelKey{vendor, string(account), string(route), model, class, kind, tier, currency}
	if !found || item.State != seam.UsageValuationEstimated || estimate == nil {
		reason := item.Reason
		if !found && reason == "" {
			reason = "attempt_estimate_missing"
		}
		return key, displayName, usageAttemptValue{reasons: []string{reason}}, true
	}
	value := usageAttemptValue{priced: true, currency: currency}
	amount := estimate.Amount
	if view.HostEstimate != nil && estimate.Coverage != "complete" && onlyHostEstimateMarker(estimate) {
		value.estimated = true
		if amount == nil {
			amount = estimate.ValuedSubtotal
		}
	} else if estimate.Coverage != "complete" || amount == nil {
		value.partial, amount = true, estimate.ValuedSubtotal
		value.reasons = append(value.reasons, estimate.MissingCategories...)
		if len(estimate.MissingCategories) == 0 {
			value.reasons = append(value.reasons, "estimate_coverage_"+estimate.Coverage)
		}
	}
	if amount != nil && estimate.Currency != nil && *estimate.Currency != "" && seam.ValidMoneyAmount(*amount) {
		value.amount = *amount
	}
	return key, displayName, value, true
}

// apply adds one attempt outcome with the window valuation's semantics: a
// partial estimate counts as valued (its subtotal) AND unpriced, and also as
// PartialAttempts so the display can tell the two apart; an unusable amount or
// currency counts as unpriced only.
func (g *usageModelSum) apply(v usageAttemptValue) {
	g.row.AttemptCount++
	if !v.priced {
		g.row.UnpricedAttempts++
		g.complete = false
		for _, reason := range v.reasons {
			recordUsageValuationReason(g, reason)
		}
		return
	}
	if v.partial {
		g.complete = false
		g.row.UnpricedAttempts++
		for _, reason := range v.reasons {
			recordUsageValuationReason(g, reason)
		}
	}
	if v.amount == "" || !g.sum.add(v.amount) {
		if !v.partial {
			g.row.UnpricedAttempts++
		}
		recordUsageValuationReason(g, "estimate_amount_or_currency_unavailable")
		g.complete = false
		return
	}
	g.row.ValuedAttempts++
	if v.estimated {
		g.row.EstimatedAttempts++
	}
	if v.partial {
		g.row.PartialAttempts++
	}
}

// onlyHostEstimateMarker reports that the estimate is incomplete for no reason
// but its counters being the host's estimate (pricing marks that as
// usage_coverage_estimated; older lines keep only the coverage).
func onlyHostEstimateMarker(e *seam.PricingEstimate) bool {
	for _, missing := range e.MissingCategories {
		if missing != "usage_coverage_estimated" {
			return false
		}
	}
	return true
}
