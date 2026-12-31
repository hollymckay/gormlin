package goalruntime

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/jeffpierce/gormlin/internal/conversation"
	"github.com/jeffpierce/gormlin/internal/diag"
	"github.com/jeffpierce/gormlin/internal/goals"
	outcomeclass "github.com/jeffpierce/gormlin/internal/outcome"
	"github.com/jeffpierce/gormlin/internal/seam"
)

type terminalStore interface {
	OpenMessageWorkProducer(context.Context, context.Context, seam.OpaqueID) (*conversation.WorkProducer, seam.WorkProducerIdentity, seam.Accepted, error)
	AdmitWake(context.Context, *conversation.WorkProducer, seam.WakeCreateCommand, ...conversation.WakeAdmissionCommitHook) (seam.WakeAdmission, error)
	ListPendingInboxForConversation(context.Context, seam.OpaqueID, seam.OpaqueID) ([]seam.InboxItem, error)
}

type commandBoundaryStore interface {
	terminalStore
	OpenGoalCommandWorkProducer(context.Context, context.Context, seam.OpaqueID, seam.ConversationCoordinate, seam.OpaqueID) (*conversation.WorkProducer, seam.WorkProducerIdentity, error)
}

func (r *Runtime) ObserveTerminal(ctx, lifetime context.Context, store terminalStore, snapshot seam.GoalExecutionSnapshot,
	command seam.SendCommand, binding seam.BindingCoordinate, bindingIntent seam.WorkBindingIntent, route *seam.RouteModelCoordinate, configRevision uint64, outcome seam.Outcome, failure *seam.TypedError, paced bool) (resultErr error) {
	if r == nil || r.store == nil || store == nil || snapshot.GoalID == "" || snapshot.WorkRole != "primary" {
		return fmt.Errorf("goal terminal observation lacks exact primary scope")
	}
	defer func() {
		if resultErr != nil {
			recordCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
			defer cancel()
			resultErr = errors.Join(resultErr, r.store.RecordOperationContinuationFailure(recordCtx, snapshot.GoalID, snapshot.OperationID, resultErr.Error()))
		}
	}()
	page, err := r.ReadBoundaryGoal(ctx, seam.GoalReadQuery{GoalID: snapshot.GoalID, PrincipalID: snapshot.PrincipalID, StandingAgentID: snapshot.StandingAgentID, Limit: 1})
	if err != nil {
		return err
	}
	if len(page.Goals) != 1 {
		return fmt.Errorf("goal terminal target is unavailable")
	}
	view := page.Goals[0]
	target := view.Target.Current
	for _, receipt := range view.Receipts {
		if receipt.Action == seam.GoalComplete && completionTouchesOperation(receipt, snapshot.OperationID) {
			_, snapshotErr := r.RecordCompletionAccounting(ctx, snapshot.PrincipalID, snapshot.GoalID, receipt.ReceiptID, true)
			if snapshotErr != nil {
				return fmt.Errorf("goal completion accounting settlement: %w", snapshotErr)
			}
			break
		}
	}
	observation := seam.GoalContinuationObservation{GoalID: snapshot.GoalID, GoalRevision: view.Revision, BoundaryOperationID: snapshot.OperationID, ObservedAt: time.Now().UTC(),
		OutstandingChildWork: append([]seam.OpaqueID(nil), view.ChildWorkOrigins...)}
	observation.OutstandingDAGRuns, err = r.outstandingDAGRuns(ctx, view, snapshot.PrincipalID)
	if err != nil {
		return err
	}
	items, err := store.ListPendingInboxForConversation(ctx, target.ConversationID, snapshot.PrincipalID)
	if err != nil {
		return err
	}
	for _, item := range items {
		observation.PendingInboxItemIDs = append(observation.PendingInboxItemIDs, item.ItemID)
	}
	var code seam.Code
	if failure != nil {
		code = failure.Code
	}
	matchedInterrupts := matchingInboxInterruptItems(items, snapshot.OperationID, outcome, code)
	if outcome != seam.OutcomeCompleted && len(matchedInterrupts) == 0 {
		if outcome == seam.OutcomeFailed && failure != nil {
			cause := safeGoalFailureCause(failure)
			observation.TurnFailure = &seam.GoalTurnFailure{Code: code, Cause: cause, ProviderStatus: failure.UnderlyingCause.ProviderStatus, Paced: paced, PacingRequired: outcomeclass.GeminiInBandTransient(failure),
				// Only a provider-phase failure is a provider wait: credential paths also use
				// RetrySafeAfterBackoff, and a broken credential must block, not wait 2 h.
				Transient: failure.Retryability == seam.RetrySafeAfterBackoff && failure.Phase == seam.PhaseProvider}
		} else if outcome == seam.OutcomeCancelled && seam.HostShutdownCancellation(ctx) {
			// The host's own shutdown cut the turn off; no operator Stop was
			// seen. The goal is not blocked: it records the interruption.
			observation.HostShutdown = true
		} else if outcome == seam.OutcomeCancelled {
			observation.OperatorStop = true
		} else {
			cause := string(code)
			if failure != nil && failure.Message != "" {
				cause = failure.Message
			}
			cause, _ = diag.RedactText(cause)
			observation.Blocker = &seam.GoalBlocker{Kind: "primary_operation_" + string(outcome), Cause: cause}
		}
	}
	observation.Budgets = r.budgetObservations(ctx, view, observation.ObservedAt)
	decision, err := r.EvaluateGoalBoundary(ctx, observation)
	if err != nil {
		return err
	}
	if outcome == seam.OutcomeCancelled && len(matchedInterrupts) == 0 {
		logCancellationClassification(snapshot, observation.HostShutdown, decision, view.State)
		if observation.OperatorStop && decision.Outcome == seam.GoalBoundaryAwaitOperator {
			slog.Default().Info("goal turn stopped by operator; goal stays active", "module", "goals", "receipt", true,
				"goal_id", snapshot.GoalID, "operation_id", snapshot.OperationID,
				"decision_id", decision.DecisionID, "decision", decision.Outcome, "goal_state_observed", view.State,
				"next_continuation_trigger", operatorStopContinuationTrigger())
		}
	}
	if len(matchedInterrupts) > 0 {
		sample, omitted, digest := interruptItemEvidence(matchedInterrupts)
		slog.Default().Info("goal terminal inbox interrupt evaluated", "module", "goals", "goal_id", snapshot.GoalID,
			"goal_revision_observed", view.Revision, "target_operation_id", snapshot.OperationID,
			"cause_code", code, "matched_item_count", len(matchedInterrupts),
			"matched_item_sample", sample, "matched_item_sample_omitted", omitted,
			"matched_item_ids_sha256", digest, "decision_id", decision.DecisionID,
			"decision", decision.Outcome, "decision_reason", decision.Reason,
			"current_goal_state", view.State)
	}
	if decision.Outcome != seam.GoalBoundaryContinueReady {
		return nil
	}
	producer, identity, accepted, err := store.OpenMessageWorkProducer(ctx, lifetime, snapshot.OperationID)
	if err != nil {
		return err
	}
	if identity.StandingAgentID != snapshot.StandingAgentID || identity.ConversationID != command.ConversationID || accepted.OperationID != snapshot.OperationID {
		return fmt.Errorf("goal continuation producer identity differs from accepted operation")
	}
	if accepted.SelectedBinding != binding {
		return fmt.Errorf("goal continuation binding differs from accepted operation")
	}
	if target.ConversationID != command.ConversationID {
		successorStore, ok := store.(commandBoundaryStore)
		// The next turn moves to another chat along a compaction chain, or because the person moved the goal.
		if !ok || (!goalTargetIncludes(view.Target, command.ConversationID) && !r.store.GoalMovedFrom(snapshot.GoalID, command.ConversationID)) {
			return fmt.Errorf("goal continuation successor is not in the recorded target chain")
		}
		producer, _, err = successorStore.OpenGoalCommandWorkProducer(ctx, lifetime, snapshot.PrincipalID, target, decision.ContinuationCommand)
		if err != nil {
			return err
		}
	}
	var parent *seam.OpaqueID
	if target.ConversationID == command.ConversationID && command.Origin != nil && command.Origin.Work != nil {
		origin := command.Origin.Work.WorkOriginID
		parent = &origin
	}
	_, err = r.admitContinuation(ctx, store, producer, snapshot.GoalID, decision, target, bindingIntent, route, configRevision, parent)
	if errors.Is(err, goals.ErrContinuationInactive) {
		return nil
	}
	return err
}

// Redact even contractually safe errors: some local failure producers wrap an
// underlying error directly. The same normalized cause is stored and compared.
func safeGoalFailureCause(failure *seam.TypedError) string {
	cause := failure.UnderlyingCause.Message
	if cause == "" {
		cause = failure.Message
	}
	safe, _ := diag.RedactText(cause)
	return safe
}

func goalTargetIncludes(target seam.GoalTarget, conversation seam.OpaqueID) bool {
	if target.StandingAgentID == "" || target.Original.StandingAgentID != target.StandingAgentID {
		return false
	}
	if target.Original.ConversationID == conversation && target.Original.StandingAgentID == target.StandingAgentID {
		return true
	}
	for _, link := range target.SuccessorLinks {
		if link.Predecessor.StandingAgentID != target.StandingAgentID || link.Successor.StandingAgentID != target.StandingAgentID {
			return false
		}
		if (link.Predecessor.ConversationID == conversation && link.Predecessor.StandingAgentID == target.StandingAgentID) ||
			(link.Successor.ConversationID == conversation && link.Successor.StandingAgentID == target.StandingAgentID) {
			return true
		}
	}
	return false
}

func completionTouchesOperation(receipt seam.GoalReceipt, operation seam.OpaqueID) bool {
	if operation != "" && receipt.SourceOperation == operation {
		return true
	}
	for _, ref := range receipt.OperationRefs {
		if ref.OperationID == operation && operation != "" {
			return true
		}
	}
	return false
}
