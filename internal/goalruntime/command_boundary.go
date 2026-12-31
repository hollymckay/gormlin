package goalruntime

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/jeffpierce/gormlin/internal/conversation"
	"github.com/jeffpierce/gormlin/internal/goals"
	"github.com/jeffpierce/gormlin/internal/seam"
)

func (r *Runtime) ObserveCommandBoundary(ctx, lifetime context.Context, store commandBoundaryStore, receipt seam.GoalReceipt,
	caller seam.GoalCommandContext, binding seam.WorkBindingIntent, route *seam.RouteModelCoordinate, configRevision uint64) error {
	return r.observeCommandBoundary(ctx, lifetime, store, receipt, caller, binding, route, configRevision, false, false)
}

// observeCommandBoundary decides a boundary that a command, a child's end or
// the check-in timer opened. A check-in continues the goal although its child
// work is still outstanding; every other rule is the same.
func (r *Runtime) observeCommandBoundary(ctx, lifetime context.Context, store commandBoundaryStore, receipt seam.GoalReceipt,
	caller seam.GoalCommandContext, binding seam.WorkBindingIntent, route *seam.RouteModelCoordinate, configRevision uint64, checkIn, hostRestart bool) error {
	if r == nil || r.store == nil || store == nil || receipt.GoalID == "" || receipt.CommandID == "" || caller.SourceConversationID == "" {
		return fmt.Errorf("goal command boundary lacks command and source conversation")
	}
	page, err := r.ReadBoundaryGoal(ctx, seam.GoalReadQuery{GoalID: receipt.GoalID, PrincipalID: caller.PrincipalID, Limit: 1})
	if err != nil {
		return err
	}
	if len(page.Goals) != 1 {
		return fmt.Errorf("goal command target is unavailable")
	}
	view := page.Goals[0]
	target := view.Target.Current
	if target.ConversationID == "" || target.StandingAgentID != view.Target.StandingAgentID || target.StandingAgentID == "" {
		return fmt.Errorf("goal command target coordinate is incomplete")
	}
	at := time.Now().UTC()
	observation := seam.GoalContinuationObservation{GoalID: receipt.GoalID, GoalRevision: view.Revision, BoundaryCommandID: receipt.CommandID,
		ObservedAt: at, CheckIn: checkIn, HostRestart: hostRestart, OutstandingChildWork: append([]seam.OpaqueID(nil), view.ChildWorkOrigins...),
		Budgets: r.budgetObservations(ctx, view, at)}
	observation.OutstandingDAGRuns, err = r.outstandingDAGRuns(ctx, view, caller.PrincipalID)
	if err != nil {
		return err
	}
	items, err := store.ListPendingInboxForConversation(ctx, target.ConversationID, caller.PrincipalID)
	if err != nil {
		return err
	}
	for _, item := range items {
		observation.PendingInboxItemIDs = append(observation.PendingInboxItemIDs, item.ItemID)
	}
	decision, err := r.EvaluateGoalBoundary(ctx, observation)
	if errors.Is(err, goals.ErrContinuationInactive) {
		return nil
	}
	if err != nil || decision.Outcome != seam.GoalBoundaryContinueReady {
		return err
	}
	if route == nil && binding == (seam.WorkBindingIntent{}) || configRevision == 0 {
		return fmt.Errorf("goal command wake lacks the current exact provider selection")
	}
	var producer *conversation.WorkProducer
	var identity seam.WorkProducerIdentity
	if caller.SourceOperationID != "" {
		var accepted seam.Accepted
		producer, identity, accepted, err = store.OpenMessageWorkProducer(ctx, lifetime, caller.SourceOperationID)
		if err != nil {
			return err
		}
		if accepted.OperationID != caller.SourceOperationID || identity.StandingAgentID != target.StandingAgentID || identity.ConversationID != target.ConversationID {
			return fmt.Errorf("goal command source operation differs from exact target")
		}
	} else {
		producer, _, err = store.OpenGoalCommandWorkProducer(ctx, lifetime, caller.PrincipalID, target, receipt.CommandID)
		if err != nil {
			return err
		}
	}
	_, err = r.admitContinuation(ctx, store, producer, receipt.GoalID, decision, target, binding, route, configRevision, nil)
	if errors.Is(err, goals.ErrContinuationInactive) {
		return nil
	}
	return err
}

// creatingOperationObserves reports whether the operation whose tool call
// created this goal now runs under it (the goal store adopts it at the create
// revision). That operation's own terminal boundary then decides the first
// continuation, after the work it starts later in the turn is linked, so the
// create command kicks none off now.
func (r *Runtime) creatingOperationObserves(ctx context.Context, receipt seam.GoalReceipt, caller seam.GoalCommandContext) bool {
	if receipt.Action != seam.GoalCreate || caller.SourceOperationID == "" {
		return false
	}
	reply, err := r.store.GoalExecutionForOperation(ctx, caller.SourceOperationID)
	if err != nil || !reply.Selected || reply.Snapshot.GoalID != receipt.GoalID {
		return false
	}
	slog.Default().Info("goal create kickoff left to the creating operation's boundary", "module", "goals", "goal_id", receipt.GoalID,
		"goal_revision", receipt.Revision, "operation_id", caller.SourceOperationID)
	return true
}
