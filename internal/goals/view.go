package goals

import (
	"sort"

	"github.com/jeffpierce/gormlin/internal/seam"
)

const goalHistoryPage = 100

// coreView is the goal's identity, current specification and lifecycle, with
// history left empty.
func (g *goal) coreView() seam.GoalView {
	spec := g.body.Spec
	normalizeSpecContent(&spec)
	original := g.body.Original
	target := seam.GoalTarget{PrincipalID: g.body.PrincipalID, StandingAgentID: g.body.StandingAgentID,
		Original: original, Current: original, SuccessorLinks: []seam.GoalTargetSuccessor{}, ChainState: "original"}
	view := seam.GoalView{GoalID: g.id(), Revision: g.revision(), State: g.body.State, Spec: spec, Target: target,
		Progress: []seam.GoalProgress{}, BudgetObservations: []seam.GoalBudgetObservation{},
		Blocker: g.body.Blocker, CreatedAt: g.job.CreatedAt, UpdatedAt: g.job.UpdatedAt, CreatedBy: g.createdBy()}
	return view
}

// createdBy reads who set the goal from its create receipt.
func (g *goal) createdBy() *seam.GoalCreator {
	for _, r := range g.body.Receipts {
		if r.Action != seam.GoalCreate {
			continue
		}
		c := &seam.GoalCreator{Actor: r.Actor}
		if r.Actor == seam.GoalActorPrimaryAgent {
			c.StandingAgentID = g.body.StandingAgentID
		}
		if r.AgentAuthority != nil {
			c.StandingAgentID, c.SetByAgentTool = r.AgentAuthority.StandingAgentID, true
		}
		return c
	}
	return nil
}

// currentView adds only the latest progress and the latest observation of each
// selected budget. Its nil history arrays are unread, not empty.
func (g *goal) currentView() seam.GoalView {
	view := g.coreView()
	view.HistoryOmitted = true
	if n := len(g.body.Progress); n > 0 {
		view.Progress = append(view.Progress, g.body.Progress[n-1].Progress)
	}
	selected := map[seam.OpaqueID]bool{}
	for _, b := range view.Spec.Budgets {
		selected[b.BudgetID] = true
	}
	for _, o := range latestBudgetObservations(g.body.Budgets) {
		if selected[o.BudgetID] {
			view.BudgetObservations = append(view.BudgetObservations, o)
		}
	}
	sort.SliceStable(view.BudgetObservations, func(i, j int) bool {
		return view.BudgetObservations[i].BudgetID < view.BudgetObservations[j].BudgetID
	})
	return view
}

func latestBudgetObservations(all []seam.GoalBudgetObservation) []seam.GoalBudgetObservation {
	ordered := append([]seam.GoalBudgetObservation(nil), all...)
	sort.SliceStable(ordered, func(i, j int) bool {
		if !ordered[i].ObservedAt.Equal(ordered[j].ObservedAt) {
			return ordered[i].ObservedAt.After(ordered[j].ObservedAt)
		}
		return ordered[i].BudgetID < ordered[j].BudgetID
	})
	seen := map[seam.OpaqueID]bool{}
	out := make([]seam.GoalBudgetObservation, 0, len(ordered))
	for _, o := range ordered {
		if !seen[o.BudgetID] {
			seen[o.BudgetID] = true
			out = append(out, o)
		}
	}
	return out
}

// lastN returns the final n items of a list and whether earlier items exist.
func lastN[T any](items []T, n int) ([]T, bool) {
	if len(items) > n {
		return items[len(items)-n:], true
	}
	return items, false
}

// detailView adds the bounded history of every section.
func (g *goal) detailView() seam.GoalView {
	view := g.coreView()
	view.ChildWorkOrigins, view.ChildOriginRefs = []seam.OpaqueID{}, []seam.GoalChildOriginReference{}
	view.UsageAttemptIDs, view.UnallocatedUsageAttemptIDs = []seam.OpaqueID{}, []seam.OpaqueID{}
	view.OperationRefs, view.Receipts = []seam.GoalOperationReference{}, []seam.GoalReceipt{}
	view.Continuations, view.Cancellations = []seam.GoalContinuationDecision{}, []seam.GoalCancellationObservation{}
	view.UsageMemberships = []seam.GoalUsageMembership{}
	view.CompletionAccounting = []seam.GoalAccountingSnapshot{}

	progress, more := lastN(g.body.Progress, goalHistoryPage)
	view.HistoryHasMore = view.HistoryHasMore || more
	for _, p := range progress {
		view.Progress = append(view.Progress, p.Progress)
	}
	receipts, more := lastN(g.body.Receipts, goalHistoryPage)
	view.HistoryHasMore = view.HistoryHasMore || more
	for _, r := range receipts {
		view.Receipts = append(view.Receipts, r)
		for _, ref := range r.OperationRefs {
			view.OperationRefs = appendUniqueOperation(view.OperationRefs, ref)
		}
	}
	decisions, more := lastN(g.body.Decisions, goalHistoryPage)
	view.HistoryHasMore = view.HistoryHasMore || more
	for _, d := range decisions {
		g.normalizeDecision(&d)
		var moreRecovery bool
		d.RecoveryObservations, moreRecovery = g.recoveryFor(d.DecisionID)
		view.HistoryHasMore = view.HistoryHasMore || moreRecovery
		view.Continuations = append(view.Continuations, d)
	}
	members := append([]membershipRecord(nil), g.body.Memberships...)
	sort.SliceStable(members, func(i, j int) bool { return members[i].AttemptID < members[j].AttemptID })
	for _, m := range members {
		view.UsageAttemptIDs = append(view.UsageAttemptIDs, m.AttemptID)
		view.UsageMemberships = append(view.UsageMemberships, m.membership())
	}
	for _, u := range g.body.Unallocated {
		view.UnallocatedUsageAttemptIDs = append(view.UnallocatedUsageAttemptIDs, u.AttemptID)
	}
	children := append([]childRecord(nil), g.body.Children...)
	sort.SliceStable(children, func(i, j int) bool { return children[i].WorkOriginID < children[j].WorkOriginID })
	for _, c := range children {
		view.ChildOriginRefs = append(view.ChildOriginRefs, seam.GoalChildOriginReference{WorkOriginID: c.WorkOriginID, ParentOperationID: c.ParentOperationID, State: c.State, Cause: c.CancelCause})
		if c.State == "outstanding" {
			view.ChildWorkOrigins = append(view.ChildWorkOrigins, c.WorkOriginID)
		}
	}
	view.BudgetObservations = append(view.BudgetObservations, latestBudgetObservations(g.body.Budgets)...)
	view.Cancellations = append(view.Cancellations, g.body.Cancellations...)
	view.CompletionAccounting = append(view.CompletionAccounting, g.body.Accounting...)
	if n := len(view.CompletionAccounting); n > 0 {
		view.Accounting = &view.CompletionAccounting[n-1].Accounting
	}
	return view
}

// recoveryFor returns the recovery observations of one decision, bounded.
func (g *goal) recoveryFor(decision seam.OpaqueID) ([]seam.GoalContinuationRecoveryObservation, bool) {
	items := []seam.GoalContinuationRecoveryObservation{}
	for _, r := range g.body.Recovery {
		if r.DecisionID == decision {
			items = append(items, r.Observation)
		}
	}
	if len(items) > goalHistoryPage {
		return items[:goalHistoryPage], true
	}
	return items, false
}

// normalizeDecision fills a decision's budget projection from the exact
// revision it was made at when it did not record one itself.
func (g *goal) normalizeDecision(item *seam.GoalContinuationDecision) {
	if item.Target.SuccessorLinks == nil {
		item.Target.SuccessorLinks = []seam.GoalTargetSuccessor{}
	}
	if item.BudgetObservations != nil {
		return
	}
	if rec, ok := g.specAt(item.GoalRevision); ok {
		projectMissingContinuationBudgets(item, rec.Spec.Budgets)
	}
}

func appendUniqueOperation(items []seam.GoalOperationReference, value seam.GoalOperationReference) []seam.GoalOperationReference {
	for _, item := range items {
		if item.OperationID == value.OperationID {
			return items
		}
	}
	return append(items, value)
}

func normalizeSpecContent(spec *seam.GoalSpec) {
	if spec.CompletionCriteria == nil {
		spec.CompletionCriteria = []string{}
	}
	if spec.Constraints == nil {
		spec.Constraints = []string{}
	}
	if spec.Permissions == nil {
		spec.Permissions = []string{}
	}
}
