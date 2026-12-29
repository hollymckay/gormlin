package usage

import (
	"context"
	"strings"

	"github.com/jeffpierce/gormlin/internal/seam"
)

// A money ceiling measures a lane priced per token (seam.PricedPerToken). The
// only model with no price is one run on the person's own hardware, and a
// money ceiling never measures it. Any other model with no price available is
// a fault: its spend cannot be measured, so under a money ceiling its request
// is held, exactly as at a reached ceiling and also in the middle of a turn,
// until the person rules on it. A lane with no money ceiling is not affected.

// reasonModelPriceUnavailable is the money decision's reason, and the
// admission's, for a request held because its model has no price.
const reasonModelPriceUnavailable = "model_price_unavailable"

// moneyProbeTokens is the sample size a price probe asks about. Any positive
// count selects the same per-token rates.
const moneyProbeTokens = 1000

// moneyPriceProbe is what the published prices say about one request's model.
// It is asked before admission, outside the writer lock.
type moneyPriceProbe struct {
	asked  bool   // a quoter is installed and was asked
	priced bool   // a published price applies (zero for a model run on this computer)
	cause  string // the quoter's cause when no price applies
	// Where the price was looked for: the pricing source, the model and tier it
	// was asked under, and the snapshot of that source ("" when none loaded).
	source, model, tier string
	snapshot            seam.OpaqueID
}

func (p moneyPriceProbe) unpriced() bool { return p.asked && !p.priced }

// state names the probe on the money admission line.
func (p moneyPriceProbe) state() string {
	switch {
	case !p.asked:
		return "not_asked"
	case p.priced:
		return "priced"
	}
	return "unpriced"
}

// holdMessage is the plain cause the person sees: the model, and that its
// price is missing.
func (p moneyPriceProbe) holdMessage(model string) string {
	if strings.Contains(p.cause, "no_successful_pricing_snapshot") {
		return "The published prices for " + model + " have not loaded, so its money ceiling cannot measure it."
	}
	return model + " has no published price, so its money ceiling cannot measure it."
}

// SetMoneyPriceQuoter installs how admission asks whether a request's model
// has a price: the valuation authority's Quote, which prices a request that has
// not happened by the same rules that value one that has, and keeps nothing.
// It is installed once, before the store is shared.
func (s *Store) SetMoneyPriceQuoter(quote func(context.Context, seam.UsageAttemptView) (seam.PricingEstimate, string)) {
	s.moneyQuoter = quote
}

// probeMoneyPrice asks for the published price of the request's model. The
// tier a request runs at is known only from its reply, so the probe asks for
// the standard tier, the tier valuation assumes when a reply names none.
func (s *Store) probeMoneyPrice(ctx context.Context, a seam.UsageAttribution) moneyPriceProbe {
	if s.moneyQuoter == nil {
		return moneyPriceProbe{}
	}
	estimate, cause := s.moneyQuoter(ctx, moneyProbeView(a, s.attempts.lastDestination(a)))
	p := moneyPriceProbe{asked: true, priced: cause == "" && estimate.Amount != nil, cause: cause,
		source: estimate.VendorID, model: estimate.VendorModelID, tier: estimate.ServiceTier, snapshot: estimate.SnapshotID}
	if !p.priced && p.cause == "" {
		p.cause = "pricing_amount_unavailable"
	}
	if p.source == "" {
		p.source = a.Metadata.VendorID
	}
	if p.model == "" {
		p.model = requestModel(a)
	}
	return p
}

// moneyProbeView is the request as valuation reads one: its attribution, a
// sample of input and output tokens with no cache use, the standard tier, sent
// at its admission time (Ollama's peak and off-peak rates differ), and where
// its model last ran on this route.
func moneyProbeView(a seam.UsageAttribution, destination seam.ObservedDestination) seam.UsageAttemptView {
	return quoteView(a, destination, moneyProbeTokens, moneyProbeTokens)
}

// quoteView is a request of input and output tokens with no cache use, at
// the standard tier, sent at its admission time, as valuation reads one.
func quoteView(a seam.UsageAttribution, destination seam.ObservedDestination, input, output int64) seam.UsageAttemptView {
	count := func(n int64) *int64 { return &n }
	at := a.AdmittedAt.UTC()
	return seam.UsageAttemptView{Attribution: a, Outcome: "admitted", Coverage: "complete",
		Counters: seam.UsageCounters{InputTokens: count(input), OutputTokens: count(output),
			CacheReadTokens: count(0), CacheWriteTokens: count(0), CacheWrite5mTokens: count(0), CacheWrite1hTokens: count(0)},
		LastObservation: &seam.UsageObservation{ObservedServiceTier: "standard"}, ObservedDestination: destination,
		EffectAt: &at, DispatchedAt: &at}
}

// requestModel is the vendor model a request asks for.
func requestModel(a seam.UsageAttribution) string {
	if a.SelectedRouteModel != nil {
		return a.SelectedRouteModel.VendorModelID
	}
	return a.SelectedBinding.VendorModelID
}

// lastDestination is where the serving endpoint reported this request's model
// ran the last time it served on the same account and route, or "" when it
// never reported one. Valuation prefers it to the model's name.
func (b *book) lastDestination(a seam.UsageAttribution) seam.ObservedDestination {
	model, account, route := requestModel(a), a.SelectedBinding.AccountID, a.SelectedBinding.RouteInstanceID
	b.mu.RLock()
	defer b.mu.RUnlock()
	// The stored states are frozen and shared, so the fold reads the indexed
	// pointers directly: nothing here copies or retains one past the read.
	var latest *attemptState
	for _, st := range b.attempts {
		at := st.view.Attribution
		if st.view.ObservedDestination == "" || requestModel(at) != model ||
			at.SelectedBinding.AccountID != account || at.SelectedBinding.RouteInstanceID != route {
			continue
		}
		// Strictly later wins, so equal admission times keep the first found.
		if latest == nil || at.AdmittedAt.After(latest.view.Attribution.AdmittedAt) {
			latest = st
		}
	}
	newest := b.destinations[rateKey{account, route, model}]
	if newest != nil && (latest == nil || newest.Admitted.After(latest.view.Attribution.AdmittedAt)) {
		return newest.lane.Destination
	}
	if latest == nil {
		return ""
	}
	return latest.view.ObservedDestination
}

// unpricedLane is one model on one ceiling lane.
type unpricedLane struct {
	scope seam.RequestLimitScope
	model string
}

// noteMoneyPrice logs a held unpriced model at WARN once per model and lane
// while it stays unpriced; a priced probe for the same model and lane clears
// the mark, so losing the price again is warned again. It runs under opMu.
func (s *Store) noteMoneyPrice(a seam.UsageAttribution, p moneyPriceProbe, held bool) {
	if !p.asked {
		return
	}
	key := unpricedLane{scope: policyScope(a), model: requestModel(a)}
	if p.priced {
		delete(s.unpricedWarned, key)
		return
	}
	if !held || s.unpricedWarned[key] {
		return
	}
	if s.unpricedWarned == nil {
		s.unpricedWarned = map[unpricedLane]bool{}
	}
	s.unpricedWarned[key] = true
	snapshot := string(p.snapshot)
	if snapshot == "" {
		snapshot = "none_loaded"
	}
	s.log.Warn("usage: money ceiling holds a model with no price", "module", "usage",
		"operation_id", a.OperationID, "attempt_id", a.AttemptID, "vendor_id", a.Metadata.VendorID,
		"vendor_model_id", key.model, "intended_class", a.Metadata.IntendedClass, "billing_lane_id", a.Metadata.BillingLaneID,
		"account_id", a.SelectedBinding.AccountID, "route_instance_id", a.SelectedBinding.RouteInstanceID,
		"route_type_id", a.SelectedBinding.RouteTypeID, "price_source", p.source, "price_model_id", p.model,
		"price_tier", p.tier, "pricing_snapshot_id", snapshot, "cause", p.cause,
		"effect", "requests to this model on this lane are held under its money ceiling until it has a price")
}
