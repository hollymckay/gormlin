package usage

import (
	"context"
	"math/big"
	"sort"
	"time"

	"github.com/jeffpierce/gormlin/internal/seam"
)

// Only disk rows have a stable address. Never retain a live pointer, a
// decoded request or a pricing estimate in a rolling window.
type moneyAddress struct {
	path   string
	offset int64
}

func (e *entry) address() moneyAddress { return moneyAddress{e.path, e.Position.Offset} }

type moneyTerm struct {
	id                 seam.OpaqueID
	amount, gap        string
	ref                seam.MoneyPolicyEstimateReference
	variable, noEffect bool
}

type priorSpend struct {
	basis    uint64
	boundary map[moneyAddress]seam.OpaqueID

	terms map[moneyAddress]*moneyTerm
	total exactMoneySum
}

// A position orders a frozen selection deterministically for requalification,
// but never breaks a tie in the money measure. Include the entire time tie
// at 10,001 and order by full ID before applying either cut. Usually even
// the first excluded ID is already in the preceding window.
func (s *Store) policyHead(ctx context.Context, candidates []reference, limit int, prior, next *priorSpend) ([]reference, error) {
	n := min(len(candidates), limit+1)
	if n == 0 {
		return nil, nil
	}
	at := func(r reference) time.Time {
		if r.live != nil {
			return r.live.view.Attribution.AdmittedAt
		}
		return r.disk.Admitted
	}
	cutoff := at(candidates[n-1])
	end := n
	for end < len(candidates) && at(candidates[end]).Equal(cutoff) {
		end++
	}
	head := append([]reference(nil), candidates[:end]...)
	var need []reference
	byAddress := map[moneyAddress]*entry{}
	for i, r := range head {
		if r.disk == nil {
			continue
		}
		if id := prior.boundary[r.disk.address()]; id != "" {
			r.disk.ID = id
			continue
		}
		if old := prior.terms[r.disk.address()]; old != nil {
			r.disk.ID = old.id
			continue
		}
		// Untied rows inside the bound will be decoded in the valuation pass.
		if i < limit && (i == 0 || !at(head[i-1]).Equal(at(r))) && (i+1 == len(head) || !at(head[i+1]).Equal(at(r))) {
			continue
		}
		need = append(need, r)
		byAddress[r.disk.address()] = r.disk
	}
	for len(need) > 0 {
		k := min(len(need), moneyPolicyValuationBatch)
		rows, _, err := s.attempts.frozenRows(ctx, need[:k])
		if err != nil {
			return nil, err
		}
		for _, st := range rows {
			byAddress[moneyAddress{st.path, st.offset}].ID = st.view.Attribution.AttemptID
		}
		need = need[k:]
	}
	sort.SliceStable(head, func(i, j int) bool {
		a, b := head[i], head[j]
		if !at(a).Equal(at(b)) {
			return at(a).After(at(b))
		}
		return a.attribution().AttemptID > b.attribution().AttemptID
	})
	if n > limit && next != nil {
		next.boundary = map[moneyAddress]seam.OpaqueID{}
		for _, r := range head[limit:min(len(head), 2*limit)] {
			if r.disk != nil {
				next.boundary[r.disk.address()] = r.disk.ID
			}
		}
	}
	return head[:n], ctx.Err()
}

// Only the entering and changed terms are decoded and priced. The old map
// and integer are immutable: concurrent captures can finish in either order.
func (s *Store) rollingMoney(ctx context.Context, c moneyPolicyCapture, gaps map[string]*moneyPolicyGapCount) ([]*moneyTerm, exactMoneySum, error) {
	q := c.summary.MoneyPolicyQuery
	var basis uint64
	var cacheable bool
	if s.priceBasis != nil {
		basis, cacheable = s.priceBasis()
	}
	var old priorSpend
	if cacheable {
		s.sumsMu.Lock()
		old = s.spend[q]
		s.sumsMu.Unlock()
	}
	sum := exactMoneySum{units: new(big.Int), scale: old.total.scale}
	if old.total.units != nil {
		sum.units.Set(old.total.units)
	}
	next := priorSpend{basis: basis, terms: make(map[moneyAddress]*moneyTerm)}
	head, err := s.policyHead(ctx, c.candidates, moneyPolicyCandidateLimit, &old, &next)
	if err != nil {
		return nil, sum, err
	}
	if len(head) > moneyPolicyCandidateLimit {
		addMoneyPolicyGap(gaps, "candidate_bound", head[moneyPolicyCandidateLimit].attribution().AttemptID)
		head = head[:moneyPolicyCandidateLimit]
	}
	terms := make([]*moneyTerm, len(head))

	for start := 0; start < len(head); start += moneyPolicyValuationBatch {
		end := min(start+moneyPolicyValuationBatch, len(head))
		var need []reference
		pending := map[moneyAddress]int{}
		states := make([]*attemptState, end-start)
		for i, r := range head[start:end] {
			if r.live != nil {
				states[i] = r.live
				continue
			}
			e := r.disk
			prev := old.terms[e.address()]
			if prev != nil && (!prev.variable || old.basis == basis || !s.priceChanged(old.basis, e.lane.Metadata, e.lane.Binding.AccountID, prev.id)) {
				terms[start+i] = prev
				next.terms[e.address()] = prev
				continue
			}
			need = append(need, r)
			pending[e.address()] = i
		}
		rows, missing, err := s.attempts.frozenRows(ctx, need)
		if err != nil {
			return nil, sum, err
		}
		for _, st := range rows {
			states[pending[moneyAddress{st.path, st.offset}]] = st
		}
		for _, g := range missing {
			terms[start+pending[g.entry.address()]] = &moneyTerm{gap: "usage_request_unreadable"}
		}
		if err := s.priceBatch(ctx, q, states, terms[start:end], gaps); err != nil {
			return nil, sum, err
		}
		for i, r := range head[start:end] {
			if r.disk == nil || states[i] == nil {
				continue
			}
			t := terms[start+i]
			next.terms[r.disk.address()] = t
			if t.amount != "" {
				sum.addSubtotal(t.amount)
			}
		}
	}
	for key, t := range old.terms {
		if t != next.terms[key] && t.amount != "" {
			sum.addSubtotal("-" + t.amount)
		}
	}
	if cacheable && len(next.terms) > 0 {
		next.total = exactMoneySum{units: new(big.Int).Set(sum.units), scale: sum.scale}
		s.keepSpend(q, next)
	}
	for i, r := range head {
		if r.live != nil && terms[i].amount != "" {
			sum.addSubtotal(terms[i].amount)
		}
	}
	return terms, sum, ctx.Err()
}

func (s *Store) keepSpend(q seam.MoneyPolicyQuery, next priorSpend) {
	const maxTerms = 10 * moneyPolicyCandidateLimit
	s.sumsMu.Lock()
	defer s.sumsMu.Unlock()
	if s.spend == nil {
		s.spend = map[seam.MoneyPolicyQuery]priorSpend{}
	}
	delete(s.spend, q)
	n := len(next.terms) + len(next.boundary)
	for _, p := range s.spend {
		n += len(p.terms) + len(p.boundary)
	}
	if n > maxTerms || len(s.spend) >= 1024 {
		clear(s.spend)
		s.log.Warn("usage: rolling money windows reached bound", "terms", n, "max_terms", maxTerms)
	}
	s.spend[q] = next
}
