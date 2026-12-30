package usage

import (
	"context"
	"errors"
	"time"

	"github.com/jeffpierce/gormlin/internal/seam"
)

type moneyPolicyCapture struct {
	summary seam.MoneyPolicySummary
	// Include every compatible candidate, not only priced/qualified rows.
	// Ambiguous identity, open, no-effect and over-bound evidence all matter
	// when the admission writer requalifies this measurement.
	candidates []reference
}

type moneyPolicyGapCount struct {
	count   int
	samples []seam.OpaqueID
}

func (s *Store) SetMoneyPolicyValuator(value interface {
	seam.UsageCapturedValuator
	UsagePriceBasis() (uint64, bool)
	UsagePriceChanged(uint64, seam.UsageBindingMetadata, seam.OpaqueID, seam.OpaqueID) bool
}) {
	s.moneyValuator = value.ValueCapturedAttempts
	s.priceBasis = value.UsagePriceBasis
	s.priceChanged = value.UsagePriceChanged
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
	out.candidates = s.attempts.moneyRefs(q, effectiveEnd)
	s.log.Debug("usage: money policy capture", "module", "usage", "candidates", len(out.candidates), "capture_duration_ms", time.Since(started).Milliseconds())
	return out, ctx.Err()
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
	b.rollDay()
	b.mu.RLock()
	defer b.mu.RUnlock()
	var refs []reference
	for k, rows := range b.history {
		e := entry{lane: k.lane, Admitted: q.WindowStart}
		if !moneyCandidate(e.attribution(), q, end) {
			continue
		}
		for _, r := range rows {
			at := time.Unix(0, r.admitted)
			if !at.Before(q.WindowStart) && at.Before(end) {
				e := k.entry(r)
				refs = append(refs, reference{disk: &e})
			}
		}
	}
	for _, st := range b.attempts {
		if moneyCandidate(st.view.Attribution, q, end) {
			refs = append(refs, reference{live: st})
		}
	}
	orderRefs(refs)
	return refs
}
