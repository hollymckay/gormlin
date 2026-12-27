package subscriptioncomparison

import (
	"context"
	"errors"
	"math/big"
	"sort"
	"strings"

	"github.com/jeffpierce/gormlin/internal/seam"
)

const localCoverageLimit = "Complete scan of retained local usage for this exact account and period; it does not establish all provider-account usage."

func (s *Store) ComparePeriod(ctx context.Context, request seam.SubscriptionPeriodCompareRequest) (seam.SubscriptionPeriodComparisonReply, error) {
	if err := s.ready(); err != nil {
		return seam.SubscriptionPeriodComparisonReply{}, err
	}
	if !validScope(request.SubscriptionPeriodScope) {
		return seam.SubscriptionPeriodComparisonReply{}, errors.New("subscription comparison: invalid period scope")
	}
	out := seam.SubscriptionPeriodComparisonReply{SubscriptionPeriodScope: request.SubscriptionPeriodScope,
		LocalObservationLimitation: localCoverageLimit, APIEquivalentByCurrency: make([]seam.SubscriptionAPICurrencyValue, 0)}
	knownCounters := newCounterTotals()
	amounts := make(map[apiGroupKey]*currencyTotal)
	snapshot, err := s.usage.CaptureAccountPeriod(ctx, seam.UsageAccountPeriodQuery{
		AccountID: request.AccountID, VendorID: request.VendorID, WindowStart: request.PeriodStart, WindowEnd: request.PeriodEnd,
	}, func(views []seam.UsageAttemptView) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		for _, view := range views {
			knownCounters.add(view.Counters)
			switch view.Coverage {
			case "complete":
				out.CompleteAttempts++
			case "partial":
				out.PartialAttempts++
			default:
				out.UnreportedAttempts++
			}
			if view.Attribution.Metadata.IntendedClass == "subscription" && !view.NoEffectQualified {
				out.APIEquivalentAttempts++
			}
		}
		valued, valueErr := s.valuer.ValueCapturedAttempts(ctx, views)
		if valueErr != nil {
			return valueErr
		}
		for _, item := range valued.Attempts {
			if item.State != seam.UsageValuationEstimated || item.Estimate == nil || item.Estimate.Kind != seam.PricingAPIEquivalent {
				if isSubscriptionView(views, item.AttemptID) {
					out.APIEquivalentUnpriced++
				}
				continue
			}
			estimate := item.Estimate
			if estimate.Currency == nil {
				out.APIEquivalentUnpriced++
				continue
			}
			key := apiGroupKey{currency: *estimate.Currency, tier: estimate.ServiceTier, basis: estimate.ServiceTierBasis}
			total := amounts[key]
			if total == nil {
				total = &currencyTotal{snapshotIDs: make(map[seam.OpaqueID]struct{})}
				amounts[key] = total
			}
			if estimate.SnapshotID != "" {
				total.snapshotIDs[estimate.SnapshotID] = struct{}{}
			}
			known := estimate.ValuedSubtotal
			if known == nil {
				known = estimate.Amount
			}
			if known == nil {
				total.unpriced++
				out.APIEquivalentUnpriced++
				continue
			}
			if !decimalAmount.MatchString(*known) {
				return errors.New("subscription comparison: retained estimate amount is not an exact decimal")
			}
			if !total.add(*known) {
				return errors.New("subscription comparison: invalid or overflowing retained estimate amount")
			}
			total.priced++
			if estimate.Amount != nil {
				total.complete++
			} else {
				total.partial++
			}
		}
		return nil
	})
	if err != nil {
		return seam.SubscriptionPeriodComparisonReply{}, err
	}
	out.UsageRevision, out.UsageCapturedAt = snapshot.UsageRevision, snapshot.CapturedAt
	out.ObservedAttempts, out.MismatchedVendorAttempts = snapshot.Attempts, snapshot.MismatchedVendorAttempts
	out.MismatchedAccountAttempts = snapshot.MismatchedAccountAttempts
	out.LocalUsageScanComplete = true
	out.Counters = knownCounters.finish()
	for key, value := range amounts {
		snapshotIDs := make([]seam.OpaqueID, 0, len(value.snapshotIDs))
		for id := range value.snapshotIDs {
			snapshotIDs = append(snapshotIDs, id)
		}
		sort.Slice(snapshotIDs, func(i, j int) bool { return snapshotIDs[i] < snapshotIDs[j] })
		out.APIEquivalentByCurrency = append(out.APIEquivalentByCurrency, seam.SubscriptionAPICurrencyValue{
			Currency: key.currency, ServiceTier: key.tier, ServiceTierBasis: key.basis,
			PricingSnapshotIDs: snapshotIDs, KnownSubtotal: value.String(), PricedAttempts: value.priced,
			CompleteAmountAttempts: value.complete, PartialAmountAttempts: value.partial, UnpricedAmountAttempts: value.unpriced,
		})
	}
	sort.Slice(out.APIEquivalentByCurrency, func(i, j int) bool {
		a, b := out.APIEquivalentByCurrency[i], out.APIEquivalentByCurrency[j]
		if a.Currency != b.Currency {
			return a.Currency < b.Currency
		}
		if a.ServiceTier != b.ServiceTier {
			return a.ServiceTier < b.ServiceTier
		}
		return a.ServiceTierBasis < b.ServiceTierBasis
	})
	charge, ok, err := s.latestCharge(request.SubscriptionPeriodScope)
	if err != nil {
		return seam.SubscriptionPeriodComparisonReply{}, err
	}
	if ok {
		out.ChargeEvidence = &charge
	} else {
		out.ChargeEvidenceReason = "no_fixed_charge_evidence_for_exact_account_period"
	}
	return out, nil
}

func isSubscriptionView(views []seam.UsageAttemptView, id seam.OpaqueID) bool {
	for _, view := range views {
		if view.Attribution.AttemptID == id {
			return view.Attribution.Metadata.IntendedClass == "subscription" && !view.NoEffectQualified
		}
	}
	return false
}

// latestCharge is the newest evidence in the scope that nothing supersedes.
func (s *Store) latestCharge(scope seam.SubscriptionPeriodScope) (seam.SubscriptionChargeEvidence, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.loadLocked(); err != nil {
		return seam.SubscriptionChargeEvidence{}, false, err
	}
	superseded := make(map[seam.OpaqueID]bool)
	for _, e := range s.evidence {
		if e.SupersedesEvidenceID != "" {
			superseded[e.SupersedesEvidenceID] = true
		}
	}
	var best seam.SubscriptionChargeEvidence
	found := false
	for _, e := range s.evidence {
		if !sameScope(e, scope) || superseded[e.EvidenceID] {
			continue
		}
		if !found || e.RecordedAt.After(best.RecordedAt) || (e.RecordedAt.Equal(best.RecordedAt) && e.EvidenceID > best.EvidenceID) {
			best, found = e, true
		}
	}
	return best, found, nil
}

type counterTotals struct {
	total   int64
	n       int64
	invalid bool
}
type usageCounterTotals struct {
	values [8]counterTotals
	n      int64
}

func newCounterTotals() *usageCounterTotals { return &usageCounterTotals{} }
func (t *usageCounterTotals) add(c seam.UsageCounters) {
	values := []*int64{c.InputTokens, c.OutputTokens, c.CacheReadTokens, c.CacheWriteTokens, c.CacheWrite5mTokens, c.CacheWrite1hTokens, c.ReasoningTokens, c.TotalTokens}
	for i, value := range values {
		if value == nil || *value < 0 {
			t.values[i].invalid = true
			continue
		}
		if *value > int64(^uint64(0)>>1)-t.values[i].total {
			t.values[i].invalid = true
			continue
		}
		t.values[i].total += *value
	}
	t.n++
}
func (t *usageCounterTotals) finish() seam.UsageCounters {
	fields := make([]*int64, len(t.values))
	for i, value := range t.values {
		if t.n > 0 && !value.invalid {
			sum := value.total
			fields[i] = &sum
		}
	}
	return seam.UsageCounters{InputTokens: fields[0], OutputTokens: fields[1], CacheReadTokens: fields[2], CacheWriteTokens: fields[3], CacheWrite5mTokens: fields[4], CacheWrite1hTokens: fields[5], ReasoningTokens: fields[6], TotalTokens: fields[7]}
}

type currencyTotal struct {
	sum                                 big.Rat
	scale                               int
	priced, complete, partial, unpriced int64
	snapshotIDs                         map[seam.OpaqueID]struct{}
}

type apiGroupKey struct{ currency, tier, basis string }

func (t *currencyTotal) add(value string) bool {
	rational, ok := new(big.Rat).SetString(value)
	if !ok {
		return false
	}
	t.sum.Add(&t.sum, rational)
	if dot := strings.IndexByte(value, '.'); dot >= 0 && len(value)-dot-1 > t.scale {
		t.scale = len(value) - dot - 1
	}
	return true
}
func (t *currencyTotal) String() string { return t.sum.FloatString(t.scale) }
