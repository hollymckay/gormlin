package usage

import (
	"context"
	"errors"
	"time"

	"github.com/jeffpierce/gormlin/internal/seam"
)

type moneyPolicyCapture struct {
	summary seam.MoneyPolicySummary
	prior   *seam.MoneyPolicySummary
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

func (s *Store) SetMoneyPolicyValuator(value interface {
	seam.UsageCapturedValuator
	UsagePriceBasis() (uint64, bool)
}) {
	s.moneyValuator = value.ValueCapturedAttempts
	s.priceBasis = value.UsagePriceBasis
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
	selected := out.candidates[:min(len(out.candidates), moneyPolicyCandidateLimit)]
	live, old := splitRefs(selected)
	if len(old) > 0 {
		prior, err := s.priorMoney(ctx, q, asOf, old)
		if err != nil {
			return out, err
		}
		out.prior = &prior
	}
	rows, _, err := s.attempts.frozenRows(ctx, live)
	if err != nil {
		return out, err
	}
	if err := qualify(ctx, &out, rows, gaps, &local); err != nil {
		return out, err
	}
	if len(out.candidates) > moneyPolicyCandidateLimit {
		out.summary.HasMore = true
		addMoneyPolicyGap(gaps, "candidate_bound", s.attempts.referenceID(ctx, out.candidates[moneyPolicyCandidateLimit]))
	}
	out.summary.Gaps = finishMoneyPolicyGaps(gaps)
	s.log.Debug("usage: money policy capture", "module", "usage", "candidates", len(selected), "local_attempts", local, "capture_duration_ms", time.Since(started).Milliseconds())
	return out, nil
}
func qualify(ctx context.Context, out *moneyPolicyCapture, rows []*attemptState, gaps map[string]*moneyPolicyGapCount, local *int) error {
	q := out.summary.MoneyPolicyQuery
	for _, st := range rows {
		view := st.view
		if err := ctx.Err(); err != nil {
			return err
		}
		id := string(view.Attribution.AttemptID)
		out.summary.ScannedAttempts++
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
				(*local)++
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
	return ctx.Err()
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

// A historical prefix is immutable until another row joins the selection,
// the candidate bound moves, or published/retained prices change. Keep only
// its exact subtotal and the same bounded samples that leave the store.
type priorSpend struct {
	n           int
	first, last location
	basis       uint64
	sum         seam.MoneyPolicySummary
}

func (s *Store) priorMoney(ctx context.Context, q seam.MoneyPolicyQuery, asOf time.Time, refs []reference) (seam.MoneyPolicySummary, error) {
	var basis uint64
	var cacheable bool
	if s.priceBasis != nil {
		basis, cacheable = s.priceBasis()
	}
	first, last := refs[0].disk.row, refs[len(refs)-1].disk.row
	s.sumsMu.Lock()
	p := s.spend[q]
	s.sumsMu.Unlock()
	if cacheable && p.n == len(refs) && p.first == first && p.last == last && p.basis == basis {
		return p.sum, nil
	}
	c := moneyPolicyCapture{summary: seam.MoneyPolicySummary{MoneyPolicyQuery: q, AsOf: asOf, ValuedSubtotal: "0"}}
	rows, missing, err := s.attempts.frozenRows(ctx, refs)
	if err != nil {
		return c.summary, err
	}
	sortStates(rows)
	gaps := map[string]*moneyPolicyGapCount{}
	if len(missing) > 0 {
		gaps["usage_request_unreadable"] = &moneyPolicyGapCount{count: len(missing)}
		c.summary.ScannedAttempts = len(missing)
	}
	local := 0
	if err := qualify(ctx, &c, rows, gaps, &local); err != nil {
		return c.summary, err
	}
	c.summary.Gaps = finishMoneyPolicyGaps(gaps)
	sum, err := s.valueMoneyPolicyCapture(ctx, c)
	if err == nil && cacheable && len(missing) == 0 {
		s.sumsMu.Lock()
		if s.spend == nil {
			s.spend = map[seam.MoneyPolicyQuery]priorSpend{}
		}
		if len(s.spend) >= 1024 {
			clear(s.spend)
			s.log.Warn("usage: 1024 distinct money windows; retiring historical subtotals")
		}
		s.spend[q] = priorSpend{len(refs), first, last, basis, sum}
		s.sumsMu.Unlock()
	}
	return sum, err
}
