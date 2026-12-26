package goalruntime

import (
	"context"
	"testing"
	"time"

	"github.com/jeffpierce/gormlin/internal/goals"
	"github.com/jeffpierce/gormlin/internal/homes/homestest"
	"github.com/jeffpierce/gormlin/internal/providerconfig"
	"github.com/jeffpierce/gormlin/internal/seam"
)

// spendEstimates answers like the price store: a request it cannot price still
// has an estimate, with no amount and no currency.
type spendEstimates map[seam.OpaqueID]seam.PricingEstimate

func (s spendEstimates) ValueAttempts(context.Context, []seam.OpaqueID) (seam.UsageValuationReply, error) {
	panic("the budget values captured attempts")
}

func (s spendEstimates) ValueCapturedAttempts(_ context.Context, attempts []seam.UsageAttemptView) (seam.UsageValuationReply, error) {
	out := seam.UsageValuationReply{}
	for _, attempt := range attempts {
		estimate := s[attempt.Attribution.AttemptID]
		out.Attempts = append(out.Attempts, seam.UsageAttemptValuation{AttemptID: attempt.Attribution.AttemptID,
			State: seam.UsageValuationEstimated, Kind: seam.PricingEstimatedAPI, Estimate: &estimate})
	}
	return out, nil
}

func priceIn(currency, amount string) seam.PricingEstimate {
	return seam.PricingEstimate{Coverage: "complete", Currency: &currency, Amount: &amount, ValuedSubtotal: &amount}
}

// One request without a price made the goal's spend read 0, so a goal ran on
// past its spend limit whatever its other requests cost (gormlin_bugs:790).
// The goal's own turn and a woken child's turn both have to stop it.
func TestUnpricedRequestDoesNotHideSpendOverTheLimit(t *testing.T) {
	const operation = seam.OpaqueID("op")
	ownTurn := func(ctx context.Context, r *Runtime, view seam.GoalView) error {
		at := time.Now().UTC()
		_, err := r.EvaluateGoalBoundary(ctx, seam.GoalContinuationObservation{GoalID: view.GoalID, GoalRevision: view.Revision,
			BoundaryOperationID: operation, ObservedAt: at, Budgets: r.budgetObservations(ctx, view, at)})
		return err
	}
	wokenChild := func(ctx context.Context, r *Runtime, view seam.GoalView) error {
		return r.CheckGoalChildBudget(ctx, []seam.OpaqueID{view.GoalID}, "child", operation, "turn_end")
	}
	unpriced := seam.PricingEstimate{Coverage: "unavailable"}
	const missing = "requests without a price, not in this amount: 1"
	for _, tc := range []struct {
		name          string
		boundary      func(context.Context, *Runtime, seam.GoalView) error
		second        seam.PricingEstimate
		state         seam.GoalState
		value, reason string
	}{
		{"own turn", ownTurn, unpriced, seam.GoalBudgetExhausted, "1.5", missing},
		{"woken child", wokenChild, unpriced, seam.GoalBudgetExhausted, "1.5", missing},
		{"two currencies", ownTurn, priceIn("EUR", "1.5"), seam.GoalBlocked, "", "This goal's requests are priced in more than one currency, so they cannot be added up. Remove the spend budget, then resume."},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			h, err := homestest.Open(t, t.TempDir(), nil)
			if err != nil {
				t.Fatal(err)
			}
			r := New(goals.NewStore(h, originalTarget{}, nil), nil)
			usage := &recordedUsage{views: map[seam.OpaqueID]seam.UsageAttemptView{}}
			r.SetUsageReader(usage)
			r.SetValuator(spendEstimates{"first": priceIn("USD", "1.5"), "second": tc.second})
			spec := seam.GoalSpec{Objective: "ship", Target: seam.GoalTarget{StandingAgentID: "lead",
				Original: seam.ConversationCoordinate{ConversationID: "c1", StandingAgentID: "lead", HeadID: "h1"}},
				Budgets: []seam.GoalBudget{{BudgetID: "spend", Kind: seam.GoalBudgetSpend, Limit: "1", Unit: "USD", Basis: seam.GoalBudgetEstimatedAPICost}}}
			created, err := r.ApplyGoal(ctx, seam.GoalCommand{SchemaVersion: seam.SchemaGoalsApply, CommandID: "create", Action: seam.GoalCreate, Spec: &spec},
				seam.GoalCommandContext{Actor: seam.GoalActorOperator, PrincipalID: "p1", DirectHumanRequest: true})
			if err != nil {
				t.Fatal(err)
			}
			for _, id := range []seam.OpaqueID{"first", "second"} {
				view := counted(string(id), 0, 0, 10, 1)
				view.Attribution.Metadata = seam.UsageBindingMetadata{VendorID: "openai", IntendedClass: providerconfig.BillingMeteredAPI}
				usage.views[id] = view
				if err := r.AttributeUsageAttempt(ctx, created.GoalID, created.Revision, id, "primary"); err != nil {
					t.Fatal(err)
				}
			}
			read := func() seam.GoalView {
				page, err := r.ReadGoal(ctx, seam.GoalReadQuery{GoalID: created.GoalID, PrincipalID: "p1", StandingAgentID: "lead", Limit: 1})
				if err != nil || len(page.Goals) != 1 {
					t.Fatalf("read: %v", err)
				}
				return page.Goals[0]
			}
			if err := tc.boundary(ctx, r, read()); err != nil {
				t.Fatal(err)
			}
			got := read()
			if got.State != tc.state || len(got.BudgetObservations) != 1 {
				t.Fatalf("goal is %s with %+v, want %s", got.State, got.BudgetObservations, tc.state)
			}
			if o := got.BudgetObservations[0]; valueOrEmpty(o.ObservedValue) != tc.value || o.Reason != tc.reason {
				t.Fatalf("budget reads %s (%q), want %s (%q)", valueOrEmpty(o.ObservedValue), o.Reason, tc.value, tc.reason)
			}
		})
	}
}
