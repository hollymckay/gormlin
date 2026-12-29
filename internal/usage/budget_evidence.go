package usage

import (
	"math"
	"math/big"
	"time"

	"github.com/jeffpierce/gormlin/internal/seam"
)

// Only the positive finalized subtotals and ordering identity are retained for
// rebasing. Payloads, observations and credentials are never duplicated here.
type budgetContribution struct {
	at, tokens int64 // UTC nanoseconds; negative denotes an estimate
}

type budgetEvidence struct {
	observed, estimated             int64
	observedKnown, estimatedKnown   bool
	requests, inputGaps, outputGaps int
	overflow                        bool
	sorted                          bool
	chronology                      []budgetContribution
}

func addBudgetTokens(a, b int64) (int64, bool) {
	if b > math.MaxInt64-a {
		return math.MaxInt64, true
	}
	return a + b, false
}

// The product may be larger than both int64 and the browser's safe integer
// range. Do not wrap multiplication or conversion into a healthy percentage.
func budgetPercent(tokens, budget int64) int {
	n, _ := budgetPercentLimited(tokens, budget)
	return n
}

func budgetPercentLimited(tokens, budget int64) (int, bool) {
	if budget <= 0 {
		return 0, false
	}
	n := new(big.Int).Mul(big.NewInt(tokens), big.NewInt(100))
	n.Quo(n, big.NewInt(budget))
	limit := big.NewInt(int64(int(^uint(0) >> 1)))
	if n.Cmp(limit) > 0 {
		return int(^uint(0) >> 1), true
	}
	return int(n.Int64()), false
}

// addFinalized is called only during initial replay or under budget.mu. The
// caller captures gaps now, not from LastObservation during later reconciliation.
func (b *budgetTotals) addFinalized(v seam.UsageAttemptView) bool {
	if v.FinishedAt == nil || v.NoEffectQualified && v.EffectAt == nil {
		return false
	}
	return b.addDelta(v.Attribution.ConversationID, *v.FinishedAt, deltaFor(v))
}

type budgetDelta struct {
	Tokens    int64
	Estimated bool
	Known     bool
	InputGap  bool
	OutputGap bool
	Overflow  bool
}

func deltaFor(v seam.UsageAttemptView) budgetDelta {
	var d budgetDelta
	d.InputGap, d.OutputGap = tokenCounterGaps(v)
	gaps := []*bool{&d.InputGap, &d.OutputGap}
	d.Estimated = v.HostEstimate != nil
	for i, counter := range []*int64{v.Counters.InputTokens, v.Counters.OutputTokens} {
		if counter == nil || *counter < 0 {
			*gaps[i] = true // absent/invalid is never measured zero, including legacy lines
			continue
		}
		var overflow bool
		d.Known = true

		d.Tokens, overflow = addBudgetTokens(d.Tokens, *counter)
		d.Overflow = d.Overflow || overflow
	}
	return d
}
func (b *budgetTotals) addDelta(id seam.OpaqueID, finished time.Time, d budgetDelta) bool {
	e := b.conversations[id]
	if e == nil {
		if len(b.conversations) >= maxBudgetConversations {
			b.replay.Complete, b.replay.ConversationLimitReached = false, true
			return false
		}
		e = &budgetEvidence{sorted: true}
		b.conversations[id] = e
	}
	contribution := budgetContribution{finished.UTC().UnixNano(), d.Tokens}
	if d.Estimated {
		e.estimatedKnown = e.estimatedKnown || d.Known
		contribution.tokens = -d.Tokens
	} else {
		e.observedKnown = e.observedKnown || d.Known
	}
	e.overflow = e.overflow || d.Overflow
	var overflow bool
	if d.Estimated {
		e.estimated, overflow = addBudgetTokens(e.estimated, d.Tokens)
	} else {
		e.observed, overflow = addBudgetTokens(e.observed, d.Tokens)
	}
	e.overflow = e.overflow || overflow
	e.requests++
	if d.InputGap {
		e.inputGaps++
	}
	if d.OutputGap {
		e.outputGaps++
	}
	if d.Tokens > 0 {
		if n := len(e.chronology); n > 0 && contribution.at < e.chronology[n-1].at {
			e.sorted = false
		}
		e.chronology = append(e.chronology, contribution)
	}
	return true
}

func (e *budgetEvidence) project(id seam.OpaqueID, budget int64, replayComplete bool) seam.UsageSessionBudget {
	row := seam.UsageSessionBudget{ConversationID: id, CountedRequests: e.requests,
		InputGapRequests: e.inputGaps, OutputGapRequests: e.outputGaps, Coverage: seam.UsageSessionBudgetUnavailable}
	if e.observedKnown {
		n := e.observed
		row.ObservedTokens = &n
	}
	if e.estimatedKnown {
		n := e.estimated
		row.EstimatedTokens = &n
	}
	var overflow bool
	row.Tokens, overflow = addBudgetTokens(e.observed, e.estimated)
	if !e.observedKnown && !e.estimatedKnown {
		return row
	}
	percentOverflow := false
	if budget > 0 {
		n, limited := budgetPercentLimited(row.Tokens, budget)
		row.Percent = &n
		percentOverflow = limited
	}
	partial := !replayComplete || e.inputGaps > 0 || e.outputGaps > 0 || e.overflow || overflow || percentOverflow
	switch {
	case e.estimatedKnown && partial:
		row.Coverage = seam.UsageSessionBudgetPartialEstimated
	case e.estimatedKnown:
		row.Coverage = seam.UsageSessionBudgetEstimated
	case partial:
		row.Coverage = seam.UsageSessionBudgetPartial
	default:
		row.Coverage = seam.UsageSessionBudgetComplete
	}
	return row
}

func cloneBudgetRow(row seam.UsageSessionBudget) seam.UsageSessionBudget {
	if row.ObservedTokens != nil {
		n := *row.ObservedTokens
		row.ObservedTokens = &n
	}
	if row.EstimatedTokens != nil {
		n := *row.EstimatedTokens
		row.EstimatedTokens = &n
	}
	if row.Percent != nil {
		n := *row.Percent
		row.Percent = &n
	}
	return row
}
