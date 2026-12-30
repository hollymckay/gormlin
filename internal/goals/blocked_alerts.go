package goals

import (
	"context"
	"fmt"
	"math/big"
	"time"

	"github.com/jeffpierce/gormlin/internal/jobfiles"
	"github.com/jeffpierce/gormlin/internal/seam"
)

// maxBlockedCauseRunes bounds the cause a blocked-goal alert carries into a
// notification.
const maxBlockedCauseRunes = 300

// BlockedGoalAlerts is one alert event for each goal that waits on its
// operator: blocked with a recorded blocker (no_progress, an agent's block, a
// failed continuation, an unmeasurable budget, ...) or out of budget. A paused
// goal is the operator's own choice and is not one. The events are derived from
// the goal files on every read, so a restart shows the same ones, and an
// event's id names the revision at which the goal entered that state: one block
// is one event, which no later read, continuation or restart renews, while a
// new block after a resume is a new event.
func (s *Store) BlockedGoalAlerts(ctx context.Context) []seam.AlertEvent {
	jobs, err := s.jobs()
	if err != nil {
		return nil
	}
	// A goal that waits on its operator has a held envelope, which is unfinished:
	// only the unfinished goals are listed, which does not build the jobs index.
	list, err := jobs.ListUnfinished(KindGoal)
	if err != nil {
		// Every goal read fails the same way and reports it; this read runs
		// every few seconds, so it only notes the effect.
		s.log.Debug("blocked goal alerts not read", "module", "goals", "cause", err.Error(),
			"effect", "blocked goals are missing from the waiting count and alerts until the goal files read again")
		return nil
	}
	var out []seam.AlertEvent
	for _, job := range list {
		if job.State != jobfiles.StateHeld {
			continue
		}
		g, err := s.decode(ctx, job, true)
		if err != nil {
			s.log.Debug("blocked goal alert skipped", "module", "goals", "goal_id", job.ID, "cause", err.Error(),
				"effect", "this goal is missing from the waiting count and alerts")
			continue
		}
		if event, ok := blockedGoalEvent(g); ok {
			out = append(out, event)
		}
	}
	return out
}

func blockedGoalEvent(g *goal) (seam.AlertEvent, bool) {
	state := g.body.State
	if (state != seam.GoalBlocked && state != seam.GoalBudgetExhausted) || len(g.body.Specs) == 0 {
		return seam.AlertEvent{}, false
	}
	since := len(g.body.Specs)
	for since > 1 && g.body.Specs[since-2].State == state {
		since--
	}
	entered := g.body.Specs[since-1]
	cause := blockedGoalCause(g)
	if r := []rune(cause); len(r) > maxBlockedCauseRunes {
		cause = string(r[:maxBlockedCauseRunes-1]) + "…"
	}
	return seam.AlertEvent{ID: fmt.Sprintf("goal-blocked:%s:%d", g.id(), entered.Revision), EventKind: seam.AlertGoalBlocked, Source: "goals",
		GoalID: string(g.id()), ConversationID: string(g.body.Original.ConversationID), Reason: cause,
		ObservedAt: entered.CreatedAt.UTC().Format(time.RFC3339Nano)}, true
}

// blockedGoalCause is the operator's words for why the goal stopped: the
// blocker's recorded cause, or which budget ran out.
func blockedGoalCause(g *goal) string {
	if b := g.body.Blocker; b != nil {
		if b.Cause != "" {
			return b.Cause
		}
		return "The goal is blocked (" + b.Kind + "); it waits for you to resume or stop it."
	}
	latest := map[seam.OpaqueID]seam.GoalBudgetObservation{}
	for _, o := range latestBudgetObservations(g.body.Budgets) {
		latest[o.BudgetID] = o
	}
	for _, budget := range g.body.Spec.Budgets {
		o, ok := latest[budget.BudgetID]
		if !ok || o.ObservedValue == nil {
			continue
		}
		limit, okLimit := new(big.Rat).SetString(budget.Limit)
		value, okValue := new(big.Rat).SetString(*o.ObservedValue)
		if o.State == "exhausted" || okLimit && okValue && value.Cmp(limit) >= 0 {
			name, unit := budgetWords(budget)
			if o.Coverage != "complete" {
				unit += ", not every request counted"
			}
			return fmt.Sprintf("The goal's %s budget is used up (%s of %s %s); it waits for you to resume or stop it.",
				name, *o.ObservedValue, budget.Limit, unit)
		}
	}
	return "A budget of this goal is used up; it waits for you to resume or stop it."
}

// budgetWords names a budget's kind and unit as the operator reads them.
func budgetWords(budget seam.GoalBudget) (string, string) {
	switch budget.Kind {
	case seam.GoalBudgetElapsed:
		return "time", budget.Unit
	case seam.GoalBudgetTokens:
		return "token", "tokens not read from cache"
	case seam.GoalBudgetSpend:
		return "spend", budget.Unit
	}
	return string(budget.Kind), budget.Unit
}
