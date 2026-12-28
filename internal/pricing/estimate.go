package pricing

import (
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/jeffpierce/gormlin/internal/seam"
)

func (s *Store) Estimate(ctx context.Context, request seam.PricingEstimateRequest) (seam.PricingEstimate, error) {
	if err := validEstimateRequest(request); err != nil {
		return seam.PricingEstimate{}, err
	}
	request = s.resolveVendor(request)
	if request.PricingSnapshotID != "" {
		snapshot, err := s.Snapshot(ctx, request.PricingSnapshotID)
		if err != nil {
			return seam.PricingEstimate{}, err
		}
		if snapshot.VendorID != request.VendorID {
			return seam.PricingEstimate{}, fmt.Errorf("pricing: selected snapshot vendor differs from estimate")
		}
		return s.saveEstimate(ctx, request, &snapshot, "", false, "")
	}
	if prior, found, err := s.existingForMeasurement(ctx, request); err != nil || found {
		return prior, err
	}
	snapshot, err := s.latestSnapshot(ctx, request.VendorID)
	if err != nil {
		return seam.PricingEstimate{}, err
	}
	return s.saveEstimate(ctx, request, snapshot, "", false, "")
}

func (s *Store) Recalculate(ctx context.Context, estimateID, snapshotID seam.OpaqueID) (seam.PricingEstimate, error) {
	return s.recalculate(ctx, estimateID, snapshotID, false)
}

// RecalculateIfAbsent links one newly available snapshot to the exact prior
// estimate at most once. It is used by ordinary refresh, never by an explicit
// operator recalculation.
func (s *Store) RecalculateIfAbsent(ctx context.Context, estimateID, snapshotID seam.OpaqueID) (seam.PricingEstimate, error) {
	return s.recalculate(ctx, estimateID, snapshotID, true)
}

func (s *Store) recalculate(ctx context.Context, estimateID, snapshotID seam.OpaqueID, once bool) (seam.PricingEstimate, error) {
	rec, ok := s.mem.estimate(estimateID)
	if !ok {
		return seam.PricingEstimate{}, fmt.Errorf("%w: estimate %s", ErrNotRetained, estimateID)
	}
	request := rec.request
	// Older valuation attempts may have carried the canonical provider-vendor
	// identity here. Normalize only this exact supported ID mapping for the new
	// linked estimate; the retained original request/result remain untouched.
	if sourceVendor, ok := seam.PricingSourceVendorID(request.VendorID); ok {
		request.VendorID = sourceVendor
	}
	snapshot, err := s.Snapshot(ctx, snapshotID)
	if err != nil {
		return seam.PricingEstimate{}, err
	}
	if snapshot.VendorID != request.VendorID {
		return seam.PricingEstimate{}, fmt.Errorf("pricing: selected snapshot vendor differs from estimate")
	}
	completeAnthropicModelIdentity(&request, snapshot)
	if once {
		if current, found := s.recalculationFor(estimateID, snapshotID); found {
			return current, nil
		}
	}
	request.PricingSnapshotID = snapshotID
	key := ""
	if once {
		key = refreshRecalculationKey(estimateID, snapshotID)
	}
	return s.saveEstimate(ctx, request, &snapshot, estimateID, true, key)
}

func (s *Store) EstimateByID(ctx context.Context, id seam.OpaqueID) (seam.PricingEstimate, error) {
	rec, ok := s.mem.estimate(id)
	if !ok {
		return seam.PricingEstimate{}, fmt.Errorf("%w: estimate %s", ErrNotRetained, id)
	}
	return rec.result, nil
}

// EstimatesByAttemptIDs returns every retained estimate for each nonempty ID,
// in input-ID order and oldest first per ID, keeping duplicates and skipping
// missing IDs. It reads the retained records directly instead of copying them
// out of memory: pointers are gathered under the lock (at most maxEstimates at
// a time) and resolved into the output outside it, so the only result slice is
// grown once for the usual batch of IDs with one estimate each.
func (s *Store) EstimatesByAttemptIDs(ctx context.Context, ids []seam.OpaqueID) ([]seam.PricingEstimate, error) {
	hint := len(ids)
	if hint > maxEstimates {
		hint = maxEstimates
	}
	// scratch holds immutable retained records, never their values. It is
	// bounded by maxEstimates and is flushed into the output outside the lock.
	scratch := make([]*estimateRecord, 0, hint)
	out := []seam.PricingEstimate{}
	resolve := func() {
		if len(scratch) == 0 {
			return
		}
		out = slices.Grow(out, len(scratch))
		s.mem.mu.Lock()
		for _, rec := range scratch {
			out = append(out, rec.result)
		}
		s.mem.mu.Unlock()
		scratch = scratch[:0]
	}
	for _, id := range ids {
		if id == "" {
			continue
		}
		for {
			s.mem.mu.Lock()
			if len(scratch) > 0 && len(scratch)+len(s.mem.byAttempt[id]) > maxEstimates {
				s.mem.mu.Unlock()
				resolve()
				continue
			}
			for _, key := range s.mem.byAttempt[id] {
				scratch = append(scratch, s.mem.estimates[key])
			}
			s.mem.mu.Unlock()
			break
		}
	}
	resolve()
	return out, nil
}

func validEstimateRequest(request seam.PricingEstimateRequest) error {
	if request.AttemptID == "" || request.AccountID == "" || request.RouteInstanceID == "" || request.VendorID == "" {
		return fmt.Errorf("pricing: exact attempt, account, route and vendor attribution required")
	}
	if request.Kind != seam.PricingAPIEquivalent && request.Kind != seam.PricingEstimatedAPI {
		return fmt.Errorf("pricing: unsupported estimate kind")
	}
	return nil
}

func (s *Store) saveEstimate(ctx context.Context, request seam.PricingEstimateRequest, snapshot *seam.PricingSnapshot, original seam.OpaqueID, explicitRecalculation bool, refreshKey string) (seam.PricingEstimate, error) {
	if request.MeasurementFingerprint != "" && !explicitRecalculation {
		if prior, found, err := s.existingForMeasurement(ctx, request); err != nil || found {
			return prior, err
		}
		if original == "" {
			if previous, ok := s.latestEstimateFor(request.AttemptID, request.Kind); ok {
				original = previous.EstimateID
			}
		}
	}
	result := estimateResult(request, snapshot, original)
	result.EstimateID = seam.NewOpaqueID()
	rec := &estimateRecord{request: request, result: result, key: request.MeasurementFingerprint, original: original}
	if explicitRecalculation {
		rec.key = refreshKey
	}
	if dropped := s.mem.addEstimate(rec); len(dropped) > 0 {
		s.log.Debug("pricing: older estimates dropped from memory", "module", "pricing", "dropped", len(dropped), "bound", maxEstimates)
	}
	s.logEstimate(result, request, snapshot)
	return result, nil
}

func (s *Store) existingForMeasurement(ctx context.Context, request seam.PricingEstimateRequest) (seam.PricingEstimate, bool, error) {
	if request.MeasurementFingerprint == "" {
		return seam.PricingEstimate{}, false, nil
	}
	for _, rec := range s.mem.forAttempt(request.AttemptID) {
		if rec.key == request.MeasurementFingerprint && rec.result.Kind == request.Kind {
			return rec.result, true, nil
		}
	}
	return seam.PricingEstimate{}, false, nil
}

func (s *Store) latestEstimateFor(attempt seam.OpaqueID, kind string) (seam.PricingEstimate, bool) {
	var best *estimateRecord
	for _, rec := range s.mem.forAttempt(attempt) {
		if rec.result.Kind != kind {
			continue
		}
		r := rec
		if best == nil || !r.result.CalculatedAt.Before(best.result.CalculatedAt) {
			best = &r
		}
	}
	if best == nil {
		return seam.PricingEstimate{}, false
	}
	return best.result, true
}

// estimateResult is the priced result of request against snapshot, without an
// estimate ID: saveEstimate keeps it, Quote does not.
func estimateResult(request seam.PricingEstimateRequest, snapshot *seam.PricingSnapshot, original seam.OpaqueID) seam.PricingEstimate {
	calc := calculate(request, snapshot)
	coverage := "unpriced"
	if calc.complete {
		coverage = "complete"
	} else if calc.subtotal != nil {
		coverage = "partial"
	}
	amount := (*string)(nil)
	if calc.complete && calc.subtotal != nil {
		amount = calc.subtotal
	}
	result := seam.PricingEstimate{AttemptID: request.AttemptID, MeasurementFingerprint: request.MeasurementFingerprint, AccountID: request.AccountID,
		RouteInstanceID: request.RouteInstanceID, RouteTypeID: request.RouteTypeID, RouteGeneration: request.RouteGeneration, ExecutionMode: request.ExecutionMode, BillingLaneID: request.BillingLaneID, VendorID: request.VendorID, VendorModelID: request.VendorModelID, UsageModelObservationID: request.UsageModelObservationID, ModelDisplayName: request.ModelDisplayName, ModelObservationID: request.ModelObservationID, ServiceTier: request.ServiceTier, ServiceTierBasis: request.ServiceTierBasis,
		OriginalEstimateID: original, Kind: request.Kind, Amount: amount,
		ValuedSubtotal: calc.subtotal, Currency: calc.currency, Coverage: coverage, MissingCategories: calc.missing,
		CalculationVersion: seam.PricingCalculationV1, CalculatedAt: time.Now().UTC(), Components: calc.components}
	if snapshot != nil {
		result.SnapshotID = snapshot.SnapshotID
	}
	applyBandReceipt(&result, calc)
	return result
}
