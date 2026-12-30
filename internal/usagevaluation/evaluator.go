package usagevaluation

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/jeffpierce/gormlin/internal/seam"
)

const DefaultComparisonTier = "standard"

type PricingReader interface {
	Status(context.Context) (seam.PricingStatusReply, error)
	Snapshot(context.Context, seam.OpaqueID) (seam.PricingSnapshot, error)
	Estimate(context.Context, seam.PricingEstimateRequest) (seam.PricingEstimate, error)
	seam.PricingEstimateReader
}

// PricingRefreshRecalculator adds one refresh-driven link for a previously
// unpriced estimate. It is separate from explicit operator recalculation.
type PricingRefreshRecalculator interface {
	RecalculateIfAbsent(context.Context, seam.OpaqueID, seam.OpaqueID) (seam.PricingEstimate, error)
}

type PricingIdentityRecalculator interface {
	RecalculateIfIdentityImproved(context.Context, seam.OpaqueID, seam.OpaqueID) (seam.PricingEstimate, bool, error)
}

type Evaluator struct {
	usage          seam.UsageAttemptReader
	pricing        PricingReader
	comparisonTier string
}

func New(usage seam.UsageAttemptReader, pricing PricingReader, comparisonTier string) *Evaluator {
	if comparisonTier == "" {
		comparisonTier = DefaultComparisonTier
	}
	return &Evaluator{usage: usage, pricing: pricing, comparisonTier: comparisonTier}
}

func (e *Evaluator) ValueAttempts(ctx context.Context, ids []seam.OpaqueID) (seam.UsageValuationReply, error) {
	views, err := e.usage.AttemptsByID(ctx, ids)
	if err != nil {
		return seam.UsageValuationReply{}, err
	}
	return e.valueCaptured(ctx, ids, views)
}

// ValueCapturedAttempts prices the exact normalized views supplied by a
// caller. It does not re-read usage, preserving the caller's pinned usage
// snapshot when comparisons stream across multiple bounded batches.
func (e *Evaluator) ValueCapturedAttempts(ctx context.Context, views []seam.UsageAttemptView) (seam.UsageValuationReply, error) {
	ids := make([]seam.OpaqueID, 0, len(views))
	for _, view := range views {
		ids = append(ids, view.Attribution.AttemptID)
	}
	return e.valueCaptured(ctx, ids, views)
}

func (e *Evaluator) valueCaptured(ctx context.Context, ids []seam.OpaqueID, views []seam.UsageAttemptView) (seam.UsageValuationReply, error) {
	reply := seam.UsageValuationReply{ObservedAt: time.Now().UTC(), Attempts: make([]seam.UsageAttemptValuation, 0, len(ids))}
	// Index the views by position instead of copying each whole view into the
	// map; the last view for an ID wins.
	byID := make(map[seam.OpaqueID]int, len(views))
	for i := range views {
		byID[views[i].Attribution.AttemptID] = i
	}
	// Point at the retained results instead of copying them; per key the estimate
	// kept is the latest by estimateLater. The hint is capped by the real retained
	// length.
	var prior map[estimateKey]*seam.PricingEstimate
	if retained, readErr := e.pricing.EstimatesByAttemptIDs(ctx, ids); readErr == nil {
		prior = make(map[estimateKey]*seam.PricingEstimate, min(len(ids), len(retained)))
		for i := range retained {
			estimate := &retained[i]
			key := estimateKey{estimate.AttemptID, estimate.MeasurementFingerprint, estimate.Kind}
			if current, exists := prior[key]; !exists || estimateLater(*estimate, *current) {
				prior[key] = estimate
			}
		}
	}
	for _, id := range uniqueIDs(ids) {
		index, ok := byID[id]
		if !ok {
			reply.Attempts = append(reply.Attempts, seam.UsageAttemptValuation{AttemptID: id, State: seam.UsageValuationUnavailable, Reason: "usage_attempt_not_found"})
			continue
		}
		item, err := e.valueOne(ctx, views[index], prior)
		if err != nil {
			return seam.UsageValuationReply{}, err
		}
		reply.Attempts = append(reply.Attempts, item)
	}
	return reply, nil
}

type estimateKey struct {
	attempt           seam.OpaqueID
	fingerprint, kind string
}

func (e *Evaluator) valueOne(ctx context.Context, view seam.UsageAttemptView, prior map[estimateKey]*seam.PricingEstimate) (seam.UsageAttemptValuation, error) {
	request, state, reason := e.requestFor(view)
	item := seam.UsageAttemptValuation{AttemptID: view.Attribution.AttemptID, State: state, Reason: reason}
	if state != "estimable" {
		return item, nil
	}
	fingerprint, err := measurementFingerprint(view, request)
	if err != nil {
		return item, err
	}
	request.MeasurementFingerprint = fingerprint
	item.MeasurementFingerprint, item.Kind = fingerprint, request.Kind
	if rc := view.RecordedCost; rc != nil && pricedAsOneRequest(rc, view) {
		slog.Debug("usage valuation: recorded cost valued again", "module", "usage", "attempt_id", request.AttemptID,
			"decision", "revalue_recorded_line", "cause", "turn_sum_decided_band", "recorded_band", rc.ContextBand,
			"recorded_amount", rc.Amount, "recorded_currency", rc.Currency, "turn_input_tokens", tokenText(view.Counters.InputTokens),
			"last_request_input_tokens", tokenText(lastInput(view.LastObservation)), "context_threshold_tokens", tokenText(rc.ContextThresholdTokens))
	} else if rc != nil {
		b := view.Attribution.SelectedBinding
		amount, currency := rc.Amount, rc.Currency
		item.State = seam.UsageValuationEstimated
		item.Estimate = &seam.PricingEstimate{EstimateID: "recorded:" + request.AttemptID, AttemptID: request.AttemptID,
			MeasurementFingerprint: fingerprint, AccountID: b.AccountID, RouteInstanceID: b.RouteInstanceID,
			RouteTypeID: b.RouteTypeID, RouteGeneration: b.RouteGeneration, ExecutionMode: b.ExecutionMode,
			BillingLaneID: request.BillingLaneID, VendorID: request.VendorID, VendorModelID: request.VendorModelID,
			ServiceTier: request.ServiceTier, ServiceTierBasis: request.ServiceTierBasis, Kind: request.Kind,
			Amount: &amount, Currency: &currency, Coverage: rc.Coverage, Components: []seam.PricingComponent{}, MissingCategories: append([]string{}, rc.MissingCategories...), ModelDisplayName: rc.ModelDisplayName,
			CalculationVersion: "recorded", CalculatedAt: rc.At, RateSource: "recorded_usage_line",
			ContextBand: rc.ContextBand, ContextThresholdTokens: rc.ContextThresholdTokens}
		if rc.Coverage == "partial" {
			item.Estimate.Amount = nil
			item.Estimate.ValuedSubtotal = &amount
		}
		if rc.ContextBand != "" {
			est := item.Estimate
			est.ContextBandBasis, est.ContextBandRequestInputTokens, est.ContextAboveThreshold = recordedBand(rc, view)
		}
		return item, nil
	}
	// Copy the selected prior result before touching it: the reader's result is
	// never mutated and the reply never aliases the whole retained slice.
	if entry, ok := prior[estimateKey{request.AttemptID, fingerprint, request.Kind}]; ok {
		old := *entry
		// An estimate without an amount is valued again against the vendor's current
		// snapshot when that is another one; RecalculateIfAbsent keeps this to one
		// stored result per (estimate, snapshot). An estimate with any known money (amount, subtotal or priced component) is never repriced.
		if hasNoKnownMoney(old) {
			status, statusErr := e.pricing.Status(ctx)
			if statusErr == nil {
				for _, source := range status.Sources {
					if source.VendorID != request.VendorID || source.SnapshotID == "" || source.SnapshotID == old.SnapshotID {
						continue
					}
					if refresh, ok := e.pricing.(PricingRefreshRecalculator); ok {
						if linked, linkErr := refresh.RecalculateIfAbsent(ctx, old.EstimateID, source.SnapshotID); linkErr == nil &&
							(old.SnapshotID == "" || linked.Amount != nil) {
							old = linked
						}
					}
					break
				}
			}
		}
		if old.Coverage == "partial" && (old.ModelDisplayName == "" || old.ModelObservationID == "") {
			status, statusErr := e.pricing.Status(ctx)
			if statusErr == nil {
				for _, source := range status.Sources {
					if source.VendorID != request.VendorID || source.SnapshotID == "" || source.SnapshotID == old.SnapshotID {
						continue
					}
					if recalculator, ok := e.pricing.(PricingIdentityRecalculator); ok {
						if corrected, changed, recalcErr := recalculator.RecalculateIfIdentityImproved(ctx, old.EstimateID, source.SnapshotID); recalcErr == nil && changed {
							old = corrected
						}
					}
					break
				}
			}
		}
		item.State, item.Estimate = seam.UsageValuationEstimated, &old
		return item, nil
	}
	status, err := e.pricing.Status(ctx)
	if err != nil {
		item.State, item.Reason = seam.UsageValuationUnavailable, "pricing_status_unavailable"
		return item, nil
	}
	var snapshotID seam.OpaqueID
	for _, source := range status.Sources {
		if source.VendorID == request.VendorID {
			snapshotID = source.SnapshotID
			break
		}
	}
	if snapshotID != "" {
		snapshot, snapshotErr := e.pricing.Snapshot(ctx, snapshotID)
		if snapshotErr != nil {
			item.State, item.Reason = seam.UsageValuationUnavailable, "selected_pricing_snapshot_unavailable"
			return item, nil
		}
		request.PricingSnapshotID = snapshotID
		if request.VendorID == "anthropic" {
			request.ModelDisplayName, request.ModelObservationID = exactAnthropicIdentity(snapshot, request.VendorModelID)
		}
	}
	estimate, err := e.pricing.Estimate(ctx, request)
	if err != nil {
		item.State, item.Reason = seam.UsageValuationUnavailable, "pricing_estimate_unavailable"
		return item, nil
	}
	item.State, item.Estimate = seam.UsageValuationEstimated, &estimate
	return item, nil
}

func estimateLater(candidate, current seam.PricingEstimate) bool {
	if candidate.CalculatedAt.After(current.CalculatedAt) {
		return true
	}
	return candidate.CalculatedAt.Equal(current.CalculatedAt) && candidate.EstimateID > current.EstimateID
}

func uniqueIDs(ids []seam.OpaqueID) []seam.OpaqueID {
	seen := make(map[seam.OpaqueID]bool, len(ids))
	out := make([]seam.OpaqueID, 0, len(ids))
	for _, id := range ids {
		if id != "" && !seen[id] {
			seen[id] = true
			out = append(out, id)
		}
	}
	return out
}

func exactAnthropicIdentity(snapshot seam.PricingSnapshot, model string) (string, seam.OpaqueID) {
	name, observation, found := "", seam.OpaqueID(""), false
	for _, rate := range snapshot.Rates {
		if rate.VendorID != "anthropic" || rate.VendorModelID != model || rate.ModelDisplayName == "" || rate.ModelObservationID == "" {
			continue
		}
		if !found {
			name, observation, found = rate.ModelDisplayName, rate.ModelObservationID, true
			continue
		}
		if name != rate.ModelDisplayName || observation != rate.ModelObservationID {
			return "", ""
		}
	}
	if !found {
		return "", ""
	}
	return name, observation
}

func validateUsageAttempt(view seam.UsageAttemptView) error {
	if view.Attribution.AttemptID == "" {
		return fmt.Errorf("usage valuation: canonical attempt has no attempt ID")
	}
	return nil
}

// hasNoKnownMoney: a count of zero is priced "0" even without a rate, so a zero subtotal is no known money.
func hasNoKnownMoney(e seam.PricingEstimate) bool {
	return e.Amount == nil && (e.ValuedSubtotal == nil || *e.ValuedSubtotal == "0")
}

func (e *Evaluator) UsagePriceBasis() (uint64, bool) {
	p, ok := e.pricing.(interface{ UsagePriceBasis() uint64 })
	if !ok {
		return 0, false
	}
	return p.UsagePriceBasis(), true
}

func (e *Evaluator) UsagePriceChanged(since uint64, meta seam.UsageBindingMetadata, account, id seam.OpaqueID) bool {
	p, ok := e.pricing.(interface {
		UsagePriceChanged(uint64, string, seam.OpaqueID) bool
	})
	if !ok {
		return true
	}
	vendor, _ := seam.PricingSourceVendorID(meta.VendorID)
	if meta.VendorID == seam.ProviderVendorOpenAICompat {
		vendor = seam.PricingVendorForCompatAccount(string(account))
	}
	return p.UsagePriceChanged(since, vendor, id)
}
