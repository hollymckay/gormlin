package goals

import (
	"time"

	"github.com/jeffpierce/gormlin/internal/seam"
)

func (s *Store) ChildBudgetView(id seam.OpaqueID) (seam.GoalView, error) {
	g, err := s.loadForUpdate(id)
	if isMissingGoal(err) {
		return seam.GoalView{}, nil
	}
	if err != nil {
		return seam.GoalView{}, err
	}
	view := g.coreView()
	for _, m := range g.body.Memberships {
		view.UsageAttemptIDs = append(view.UsageAttemptIDs, m.AttemptID)
		view.UsageMemberships = append(view.UsageMemberships, seam.GoalUsageMembership{AttemptID: m.AttemptID, GoalRevision: m.GoalRevision, WorkRole: m.WorkRole})
	}
	for _, u := range g.body.Unallocated {
		view.UnallocatedUsageAttemptIDs = append(view.UnallocatedUsageAttemptIDs, u.AttemptID)
	}
	return view, nil
}

// A child observes the parent's budget without deciding its continuation.
func (s *Store) ObserveChildBudget(view seam.GoalView, conversation, operation seam.OpaqueID, boundary string, at time.Time, supplied []seam.GoalBudgetObservation) (seam.GoalState, bool, error) {
	defer s.lockGoal(view.GoalID, "child_budget_boundary")()
	g, err := s.loadForUpdate(view.GoalID)
	if isMissingGoal(err) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	before := g.body.State
	if childGoalHeld(g) || before == seam.GoalCompleted || s.goalStopping(g.id()) {
		return before, false, nil
	}
	if g.revision() != view.Revision {
		return before, true, nil
	}
	budgets := g.body.Spec.Budgets
	observations, err := normalizeBudgetObservations(budgets, supplied, at)
	if err != nil {
		return before, false, err
	}
	previous := latestBudgetObservations(g.body.Budgets)
	// A slow concurrent read must not supersede newer budget evidence.
	for _, prior := range previous {
		if prior.ObservedAt.After(at) {
			return before, true, nil
		}
	}
	verdict := judgeBudgets(budgets, observations, previous)
	state := before
	if verdict.exhausted {
		state = seam.GoalBudgetExhausted
	} else if verdict.blocker != nil && before == seam.GoalActive {
		state = seam.GoalBlocked
	}
	// A successful pre-send check normally needs no write. The turn-end
	// observation is saved, along with any staged first-invocation membership.
	save := boundary == "turn_end" || state != before
	priorByID := indexBudgetObservations(previous)
	for _, observation := range observations {
		save = save || observation.Unmeasured != "" || priorByID[observation.BudgetID].Unmeasured != ""
	}
	if save {
		for _, observation := range observations {
			g.body.Budgets = appendBudgetObservation(g.body.Budgets, observation)
		}
		if state != before {
			recordBoundaryState(g, seam.GoalContinuationObservation{BoundaryOperationID: operation, GoalRevision: view.Revision},
				seam.GoalContinuationDecision{RecordedAt: at}, state, verdict.blocker)
		}
		g.trigger = "child_budget_boundary"
		if err := s.save(g); err != nil {
			return before, false, err
		}
	}
	attrs := []any{"receipt", true, "goal_id", view.GoalID, "goal_revision", g.revision(), "conversation_id", conversation,
		"operation_id", operation, "boundary", boundary, "from_state", before, "state", state}
	s.logEvent("goal child budget boundary observed", append(attrs, budgetLogAttrs(budgets, observations, verdict.budget)...)...)
	return state, false, nil
}

func childGoalHeld(g *goal) bool {
	switch g.body.State {
	case seam.GoalPaused, seam.GoalStopped, seam.GoalBudgetExhausted:
		return true
	case seam.GoalBlocked:
		return g.body.Blocker != nil && (g.body.Blocker.Kind == BlockerBudgetNotMeasurable || g.body.Blocker.Kind == BlockerBudgetUsageUnreadable)
	}
	return false
}
