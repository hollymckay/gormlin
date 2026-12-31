package goalruntime

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"

	"github.com/jeffpierce/gormlin/internal/conversation"
	"github.com/jeffpierce/gormlin/internal/goals"
	"github.com/jeffpierce/gormlin/internal/seam"
)

type resumeKickoffStore interface {
	commandBoundaryStore
	resumeWakeRecovery
}

var _ resumeKickoffStore = (*conversation.Store)(nil)
var _ GoalContinuationSelection = func(context.Context, seam.GoalTarget) (seam.RouteModelCoordinate, uint64, error) {
	return seam.RouteModelCoordinate{}, 0, nil
}

// ResumeNotStarted describes a successful Resume with no new turn to admit.
// The control receipt records why, and the caller receives the saved Resume.
// Joined: the goal goes on in a turn already running or input already queued.
type ResumeNotStarted struct {
	Cause  string
	Joined bool
}

func (e ResumeNotStarted) Error() string { return e.Cause }

// resumeStateChanged reports a saved Resume whose goal could not proceed in
// the state selected by the command. The goal owner's state and cause stand.
type resumeStateChanged struct{ cause string }

func (e resumeStateChanged) Error() string { return e.cause }

func (e resumeStateChanged) Unwrap() error {
	return seam.TypedError{Code: seam.CodeJobConflict, Phase: seam.PhaseValidation, Retryability: seam.RetryNever,
		Fallback: seam.FallbackNotApplicable, Resumption: seam.ResumptionNone, Presentation: seam.PresentationUserAction,
		Message: e.cause, UnderlyingCause: seam.UnderlyingCause{Source: "internal/goalruntime", Type: "resume_state_changed"}}
}

// admitCapture keeps the wake the boundary admitted, so the receipt can name
// the operation that will run the turn.
type admitCapture struct {
	commandBoundaryStore
	wake *seam.WakeAdmission
}

func (c *admitCapture) AdmitWake(ctx context.Context, producer *conversation.WorkProducer, cmd seam.WakeCreateCommand, hooks ...conversation.WakeAdmissionCommitHook) (seam.WakeAdmission, error) {
	wake, err := c.commandBoundaryStore.AdmitWake(ctx, producer, cmd, hooks...)
	if err == nil {
		c.wake = &wake
	}
	return wake, err
}

// ResumeKickoff is what the host does after the owner saved a Resume: restore a
// saved unclaimed wake, or bind a fresh continuation in the goal's current
// conversation, and report the one outcome. A legitimate wait or an existing
// continuation returns ResumeNotStarted. A kickoff fault carries its stage and
// cause, and an immediate change in goal state carries the owner's disposition.
func (r *Runtime) ResumeKickoff(ctx, lifetime context.Context, store resumeKickoffStore, receipt seam.GoalReceipt,
	caller seam.GoalCommandContext, selectRoute GoalContinuationSelection) error {
	page, err := r.ReadBoundaryGoal(ctx, seam.GoalReadQuery{GoalID: receipt.GoalID, PrincipalID: caller.PrincipalID, Limit: 1})
	if err != nil {
		return resumeFailed(receipt, "goal_read", err)
	}
	if len(page.Goals) != 1 {
		return resumeFailed(receipt, "goal_read", fmt.Errorf("the saved goal could not be found"))
	}
	view := page.Goals[0]
	if view.State != seam.GoalActive {
		return resumeChanged(receipt, view, nil)
	}
	handled, err := r.ReconcileResumeContinuation(ctx, store, receipt, caller.PrincipalID, view.Target)
	if _, waiting := err.(ResumeNotStarted); waiting {
		return err
	}
	if errors.Is(err, goals.ErrContinuationInactive) {
		return r.resumeUnboundOutcome(ctx, receipt, caller.PrincipalID, nil)
	}
	if err != nil {
		return resumeFailed(receipt, "reconcile_previous_continuation", err)
	}
	if handled {
		return nil
	}
	route, configRevision, err := selectRoute(ctx, view.Target)
	if err != nil {
		return resumeFailed(receipt, "route_selection", err)
	}
	capture := &admitCapture{commandBoundaryStore: store}
	if err = r.ObserveCommandBoundary(ctx, lifetime, capture, receipt, caller, seam.WorkBindingIntent{}, &route, configRevision); err != nil {
		return resumeFailed(receipt, "boundary_and_wake", err)
	}
	return r.resumeOutcome(ctx, receipt, view, capture.wake)
}

func (r *Runtime) resumeOutcome(ctx context.Context, receipt seam.GoalReceipt, view seam.GoalView, wake *seam.WakeAdmission) error {
	d, err := r.store.ResumeBoundaryDecision(ctx, receipt.GoalID, receipt.CommandID)
	if err != nil {
		return resumeFailed(receipt, "outcome_read", err)
	}
	if d == nil || (d.Outcome == seam.GoalBoundaryContinueReady && wake == nil) {
		return r.resumeUnboundOutcome(ctx, receipt, view.Target.PrincipalID, d)
	}
	switch d.Outcome {
	case seam.GoalBoundaryContinueReady:
		slog.Default().Info("goal resume continuation bound", "module", "goals", "receipt", true, "goal_id", receipt.GoalID,
			"command_id", receipt.CommandID, "goal_revision", receipt.Revision, "decision_id", d.DecisionID, "continuation_command_id", d.ContinuationCommand,
			"operation_id", wake.OperationID, "work_origin_id", wake.WorkOriginID, "conversation_id", wake.Destination.ConversationID,
			"head_id", wake.Destination.HeadID, "generation", wake.Destination.Generation, "restored", false)
		return nil
	case seam.GoalBoundaryJoinInbox:
		return resumeWaiting(receipt, d, joinedQueuedInput, fmt.Sprintf("No new turn was queued: the conversation already has %d queued item(s) that carry the goal forward when delivered.", len(d.ExistingInboxItems)))
	}
	if err := resumeAwaitOutcome(receipt, view, d); err != nil {
		return err
	}
	return r.resumeUnboundOutcome(ctx, receipt, view.Target.PrincipalID, d)
}

// resumeAwaitOutcome answers a decision that parks the goal (children, operator, provider) with its
// waiting cause; it returns nil for any other outcome.
func resumeAwaitOutcome(receipt seam.GoalReceipt, view seam.GoalView, d *seam.GoalContinuationDecision) error {
	switch d.Outcome {
	case seam.GoalBoundaryAwaitChildren:
		parts := []string{}
		if n := len(view.ChildWorkOrigins); n > 0 {
			parts = append(parts, fmt.Sprintf("%d child job(s)", n))
		}
		for _, run := range d.OutstandingDAGRuns {
			parts = append(parts, "Jobs run "+string(run.RunID))
		}
		return resumeWaiting(receipt, d, "waiting_for_child_work", "No turn started: the goal is waiting for running work to finish ("+strings.Join(parts, ", ")+"). It continues when that ends.")
	case seam.GoalBoundaryAwaitOperator:
		return resumeWaiting(receipt, d, "waiting_for_operator", "No turn started: the goal is waiting for your next message in this chat or its regular check-in.")
	case seam.GoalBoundaryAwaitProvider:
		return resumeWaiting(receipt, d, "waiting_for_provider", "No turn started: the model provider was unavailable on the last turn and the goal is waiting to try again; it continues by itself.")
	}
	return nil
}

// When admission was overtaken or the exact decision prevented a turn, report
// the latest goal state separately from the saved Resume receipt.
func (r *Runtime) resumeUnboundOutcome(ctx context.Context, receipt seam.GoalReceipt, principal seam.OpaqueID, d *seam.GoalContinuationDecision) error {
	page, err := r.store.ReadGoal(ctx, seam.GoalReadQuery{GoalID: receipt.GoalID, PrincipalID: principal, Limit: 1, Projection: seam.GoalReadCurrent})
	if err == nil && len(page.Goals) != 1 {
		err = fmt.Errorf("the saved goal could not be found")
	}
	materialDecision := d != nil && d.Outcome != seam.GoalBoundaryContinueReady
	if err != nil {
		if materialDecision {
			return resumeStateChanged{cause: fmt.Sprintf("No turn started (%s). Could not read the goal's current state: %v", d.Reason, err)}
		}
		return resumeFailed(receipt, "outcome_read", err)
	}
	view := page.Goals[0]
	if view.State != seam.GoalActive || materialDecision {
		return resumeChanged(receipt, view, d)
	}
	// A Stop fences continuations before its durable receipt can change the
	// Active projection. This is a lifecycle transition, not a failed Resume.
	if r.store.GoalStopInFlight(receipt.GoalID) {
		return resumeChangedBecause(receipt, view, d, "A Stop of this goal is in flight.")
	}
	if d == nil {
		// A turn or child that ended after the Resume's reconcile may have
		// decided first. Report its actual outcome, not a generic join.
		later, cause, err := r.store.DecisionAfterResume(ctx, receipt)
		if err != nil {
			return resumeFailed(receipt, "continuation_decision", fmt.Errorf("this Resume recorded no continuation decision and the goal's later decisions could not be read: %w", err))
		}
		if later != nil {
			switch later.Outcome {
			case seam.GoalBoundaryContinueReady, seam.GoalBoundaryJoinInbox:
				return resumeJoinedLater(receipt, *later)
			}
			if err := resumeAwaitOutcome(receipt, view, later); err != nil {
				return err
			}
			return resumeChanged(receipt, view, later)
		}
		if r.store.GoalStopInFlight(receipt.GoalID) {
			return resumeChangedBecause(receipt, view, nil, "A Stop of this goal is in flight.")
		}
		return resumeFailed(receipt, "continuation_decision", fmt.Errorf("this Resume recorded no continuation decision and none followed it (%s); no continuation is running", cause))
	}
	if changed, err := r.store.ResumeLifecycleChange(receipt); err != nil {
		return resumeFailed(receipt, "wake_bind", err)
	} else if changed != nil {
		return resumeChangedBecause(receipt, view, d, fmt.Sprintf("A later %s command %s changed the goal at revision %d.", changed.Action, changed.CommandID, changed.Revision))
	}
	if d.InboxBinding != nil {
		return resumeChangedBecause(receipt, view, d, fmt.Sprintf("Decision %s is already bound to inbox item %s.", d.DecisionID, d.InboxBinding.InboxItemID))
	}
	return resumeFailed(receipt, "wake_bind", fmt.Errorf("continuation decision %s was not bound to an inbox item", d.DecisionID))
}

func resumeChanged(receipt seam.GoalReceipt, view seam.GoalView, d *seam.GoalContinuationDecision) error {
	return resumeChangedBecause(receipt, view, d, "")
}

func resumeChangedBecause(receipt seam.GoalReceipt, view seam.GoalView, d *seam.GoalContinuationDecision, detail string) error {
	state := string(view.State)
	if view.State == seam.GoalBudgetExhausted {
		state = "out of budget"
	}
	cause := fmt.Sprintf("This Resume queued no turn. The goal is now %s.", state)
	var decisionID seam.OpaqueID
	var reason string
	if d != nil {
		decisionID, reason = d.DecisionID, d.Reason
	}
	if detail != "" {
		cause += " " + detail
	} else if view.Blocker != nil && view.Blocker.Cause != "" {
		cause += " " + view.Blocker.Cause
	} else if reason != "" && reason != string(view.State) {
		cause += fmt.Sprintf(" The continuation decision reported %s.", reason)
	}
	slog.Default().Info("goal resume continuation state changed", "module", "goals", "receipt", true, "goal_id", receipt.GoalID,
		"command_id", receipt.CommandID, "receipt_id", receipt.ReceiptID, "resume_revision", receipt.Revision,
		"goal_revision", view.Revision, "state", view.State, "decision_id", decisionID, "cause", cause)
	return resumeStateChanged{cause: cause}
}

func resumeWaiting(receipt seam.GoalReceipt, d *seam.GoalContinuationDecision, code, cause string) error {
	slog.Default().Info("goal resume continuation waiting", "module", "goals", "receipt", true, "goal_id", receipt.GoalID, "command_id", receipt.CommandID,
		"receipt_id", receipt.ReceiptID, "goal_revision", receipt.Revision, "decision_id", d.DecisionID, "stage", "continuation_outcome", "cause", cause, "cause_code", code,
		"outcome", d.Outcome, "effect", "resume saved; no turn queued")
	return ResumeNotStarted{Cause: cause, Joined: code == joinedQueuedInput}
}

const joinedQueuedInput = "joined_queued_input"

// resumeJoinedLater answers a Resume whose own boundary was overtaken: the goal's turn (or a child's end)
// decided after this Resume was saved, so that decision owns the next step. Nothing failed and nothing
// second is started.
func resumeJoinedLater(receipt seam.GoalReceipt, d seam.GoalContinuationDecision) error {
	var running seam.OpaqueID
	if d.Admission != nil {
		running = d.Admission.OperationID
	}
	message := "goal resume left the next step to a later continuation decision"
	if d.Outcome == seam.GoalBoundaryJoinInbox {
		message = "goal resume joined existing queued input"
	} else if running != "" {
		message = "goal resume joined a running continuation"
	}
	slog.Default().Info(message, "module", "goals", "receipt", true, "goal_id", receipt.GoalID,
		"command_id", receipt.CommandID, "receipt_id", receipt.ReceiptID, "resume_revision", receipt.Revision, "decision_id", d.DecisionID,
		"decision_goal_revision", d.GoalRevision, "decision_outcome", d.Outcome, "continuation_command_id", d.ContinuationCommand,
		"boundary_operation_id", d.BoundaryOperationID, "boundary_command_id", d.BoundaryCommandID, "running_operation_id", running,
		"cause", "later_decision_owns_next_step", "effect", "resume saved and the goal is active; no second continuation started")
	return ResumeNotStarted{Cause: fmt.Sprintf("a later continuation decision owns the next step (decision %s, %s, at goal revision %d)", d.DecisionID, d.Outcome, d.GoalRevision), Joined: true}
}

func resumeFailed(receipt seam.GoalReceipt, stage string, err error) error {
	slog.Default().Error("goal resume refused", "module", "goals", "receipt", true, "goal_id", receipt.GoalID, "command_id", receipt.CommandID,
		"receipt_id", receipt.ReceiptID, "goal_revision", receipt.Revision, "stage", stage, "cause", err.Error(), "effect", "resume saved; the continuation failed")
	return fmt.Errorf("No turn could start (%s): %w", stage, err)
}
