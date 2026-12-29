package usage

import (
	"context"
	"sort"
	"time"

	"github.com/jeffpierce/gormlin/internal/seam"
)

type crossingKey struct {
	conversation seam.OpaqueID
	percent      int
}

// Rebase on finished time, independently of replay order.
// The crossing's evidence is current; At is the first qualifying contribution.
func (b *budgetTotals) projectCrossings(id seam.OpaqueID, evidence *budgetEvidence, row seam.UsageSessionBudget) {
	for _, percent := range budgetThresholds {
		delete(b.crossings, crossingKey{id, percent})
	}
	if row.Percent == nil || b.budget <= 0 {
		return
	}
	if !evidence.sorted {
		sort.Slice(evidence.chronology, func(i, j int) bool {
			// Equal instants have the same crossing time, in either order.
			return evidence.chronology[i].at < evidence.chronology[j].at
		})
		evidence.sorted = true
	}
	for _, percent := range budgetThresholds {
		if *row.Percent < percent {
			continue
		}
		basis := "estimated"
		measured := row.ObservedTokens != nil && budgetPercent(*row.ObservedTokens, b.budget) >= percent
		if measured {
			basis = "known_subtotal"
			if row.Coverage == seam.UsageSessionBudgetComplete {
				basis = "measured"
			}
		}
		var total int64
		var at time.Time
		for _, contribution := range evidence.chronology {
			n := contribution.tokens
			if n < 0 {
				if measured {
					continue
				}
				n = -n
			}
			total, _ = addBudgetTokens(total, n)
			if budgetPercent(total, b.budget) >= percent {
				at = time.Unix(0, contribution.at).UTC()
				break
			}
		}
		b.crossings[crossingKey{id, percent}] = BudgetCrossing{Conversation: id, Percent: percent,
			Tokens: row.Tokens, Budget: b.budget, At: at, Standing: row, Basis: basis, ConfigRevision: b.revision}
	}
}

// Only the coherent committed publication is current. A failed update removes
// all purported-current crossings until a later successful publication.
func (s *Store) SessionBudgetCrossings(_ context.Context) []BudgetCrossing {
	b := s.budget
	b.mu.Lock()
	defer b.mu.Unlock()
	if !b.initialized || b.failure != nil {
		return nil
	}
	out := make([]BudgetCrossing, 0, len(b.crossings))
	for _, crossing := range b.crossings {
		crossing.Standing = cloneBudgetRow(crossing.Standing)
		out = append(out, crossing)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Conversation != out[j].Conversation {
			return out[i].Conversation < out[j].Conversation
		}
		return out[i].Percent < out[j].Percent
	})
	return out
}
