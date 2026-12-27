package message

import (
	"context"
	"time"

	"github.com/jeffpierce/gormlin/internal/seam"
)

// steerStore is the conversation store's side of a steer.
type steerStore interface {
	seam.InboxControlStore
	// SteerAllowed refuses an actor who may not steer the operation.
	SteerAllowed(ctx context.Context, actor seam.LiveControlActor, operation seam.OpaqueID) error
	// TaskSteerTarget resolves a steer addressed to any turn of a Jobs attempt
	// to the attempt's newest operation. isTask is false for every other
	// operation; an attempt that is over is refused.
	TaskSteerTarget(ctx context.Context, req seam.LiveControlBegin) (operation seam.OpaqueID, isTask bool, err error)
	// KeepForNextTurn leaves the queued steer to the turn after the one it cuts;
	// false when the running turn has already taken it.
	KeepForNextTurn(command seam.OpaqueID) bool
	// WithdrawTaskHold closes the attempt's open task_hold for a queued steer.
	// It refuses, and takes the steer back out of the queue, when the attempt
	// ended meanwhile.
	WithdrawTaskHold(ctx context.Context, command seam.LiveControlCommand) (*seam.WithdrawnHold, error)
	// NoteSteer records on the steer's receipt what it did.
	NoteSteer(command seam.OpaqueID, disposition string, moved []seam.OpaqueID, hold *seam.WithdrawnHold) (seam.LiveControlCommand, error)
}

// controlInboxSteer makes the agent read a steer now. Its text is queued first,
// so a text that cannot be queued disturbs nothing. Then the commands the agent
// waits on move to the background and it reads the text in the same turn; if it
// is writing, or waits on something that cannot be moved, the turn is cut and
// the text opens the next one; if it sits between two calls, the boundary it is
// at takes the text. While a goal holds the text back from the running turn, no
// boundary of it takes the text, so the turn is cut there too: the commands it
// waited on run on, and the text waits for the first turn the goal allows.
func (a *Authority) controlInboxSteer(ctx context.Context, store steerStore, req seam.LiveControlBegin) (seam.LiveControlCommand, error) {
	arrived, by := time.Now(), liveControlActor(req.Actor)
	refused := func(err error) (seam.LiveControlCommand, error) {
		a.logWith(req.Target.OperationID, "").Info("steer refused", "receipt", true, "control_command_id", req.CommandID, "steered_by", by,
			"cause", err.Error(), "effect", "the agent's turn goes on")
		return seam.LiveControlCommand{}, err
	}
	operation, isTask, err := store.TaskSteerTarget(ctx, req)
	if err == nil && !isTask {
		operation, err = req.Target.OperationID, store.SteerAllowed(ctx, req.Actor, req.Target.OperationID)
	}
	if err != nil {
		return refused(err)
	}
	req.Target.OperationID = operation
	if isTask && a.stoppedByOther(operation) {
		return refused(seam.TypedError{Code: seam.CodeCancelled, Phase: seam.PhaseCancellation, Retryability: seam.RetryNever,
			Fallback: seam.FallbackNever, Resumption: seam.ResumptionNone, Presentation: seam.PresentationUserAction,
			Message:         "The steer was not sent: someone already stopped this worker, and the stop ends its task.",
			UnderlyingCause: seam.UnderlyingCause{Source: "internal/message", Type: seam.CauseTaskOver}})
	}
	waiting := a.waitingCommands(ctx, req.Actor, operation)
	// What the model reads, with its author's line, as the queue would deliver it.
	text, fits := steerText([]seam.InboxItem{req.SteerItem()})
	if len(waiting) > 0 && fits {
		// A native turn has no tool boundary of the host's: its provider takes the text.
		if command, delivered := a.steerNow(ctx, req, text); delivered {
			return a.noteSteerNow(command, a.moveCommands(ctx, req.Actor, operation, waiting)), nil
		}
	}
	submitted, err := store.SubmitInboxControl(ctx, req)
	if err != nil {
		return refused(err)
	}
	if submitted.Command.Result != nil && submitted.Command.Result.Disposition != "" {
		return submitted.Command, nil // a repeat of a steer that has acted
	}
	a.rememberInboxOwner(submitted.Owner)
	defer a.scheduleInbox(submitted.Item.ConversationID)
	held := !seam.InboxScopeDirectOperator.Takes(submitted.Item) && a.goalHoldsBoundary(ctx, submitted.Item.ConversationID)
	// All that comes before the cut is done before the commands move: once they
	// have, the turn goes on by itself towards its next request.
	cut := a.steerCuts(operation, isTask, len(waiting), held) && store.KeepForNextTurn(req.CommandID)
	var hold *seam.WithdrawnHold
	if cut && isTask {
		if hold, err = store.WithdrawTaskHold(ctx, submitted.Command); err != nil {
			return refused(err)
		}
	}
	moved := a.moveCommands(ctx, req.Actor, operation, waiting)
	disposition, outcome := seam.LiveDispositionDelivered, seam.CancelOutcome("")
	if len(moved) > 0 && !cut {
		disposition = seam.LiveDispositionMoved
	}
	if cut {
		if outcome, err = a.CancelWithCause(seam.WithCancelActor(context.WithoutCancel(ctx), by, "inbox.steer"), operation, cancellationCauseSteer); err != nil {
			return submitted.Command, err
		}
		if outcome != seam.CancelNotFound {
			disposition = seam.LiveDispositionCut
		}
	}
	a.logWith(operation, "").Info("steer sent", "receipt", true, "control_command_id", req.CommandID, "steered_by", by,
		"disposition", disposition, "goal_holds_text", held, "moved_job_ids", moved, "outcome", outcome, "hold_withdrawn", hold != nil,
		"elapsed_ms", time.Since(arrived).Milliseconds())
	return store.NoteSteer(req.CommandID, disposition, moved, hold)
}

func (a *Authority) stoppedByOther(operation seam.OpaqueID) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	op := a.inFlight[operation]
	return op != nil && op.cancelRequested && op.cancellationCause != cancellationCauseSteer
}

// steerCuts decides whether a steer has to cut the operation's turn. waiting
// counts the commands it can move instead. held says that a goal keeps the text
// from every boundary of the running turn, so moving them would not help.
//
// A turn that is not a Jobs worker's and has no request under way is left
// alone: nothing is being written, and what it was given is in no history yet,
// so its next turn would not have it. A Jobs task carries that input itself.
func (a *Authority) steerCuts(operation seam.OpaqueID, isTask bool, waiting int, held bool) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	op := a.inFlight[operation]
	if op == nil || op.cancelRequested {
		return isTask
	}
	if op.operatorWaitActive || op.hostCalls > waiting {
		return true
	}
	var v *liveInvocation
	if a.live != nil {
		v = a.live.invocations[operation]
	}
	switch {
	case v == nil:
		return isTask
	case !v.ordinary: // steerNow could not reach the native turn, or it runs no host command
		return isTask || waiting > 0 || v.target.Provider.Phase == seam.ProviderLiveRunning
	case waiting > 0 || v.host.phase == "host_tool_round":
		return held
	}
	return isTask || v.host.phase == "provider_request"
}

// waitingCommands are the commands the operation waits on that can move to the
// background.
func (a *Authority) waitingCommands(ctx context.Context, actor seam.LiveControlActor, operation seam.OpaqueID) []seam.JobWaiterTarget {
	var target seam.LiveControlTarget
	if err := a.attachForegroundWaiters(ctx, actor, operation, &target); err != nil {
		a.logWith(operation, "").Warn("waiting commands unreadable", "receipt", true, "cause", err.Error(), "effect", "none is moved to the background")
	}
	return target.ForegroundWaiters
}

// moveCommands moves waiting commands to the background as Run in background
// does, and returns the jobs that now run there.
func (a *Authority) moveCommands(ctx context.Context, actor seam.LiveControlActor, operation seam.OpaqueID, waiting []seam.JobWaiterTarget) []seam.OpaqueID {
	var moved []seam.OpaqueID
	for _, waiter := range waiting {
		admission, err := a.live.foreground.Detach(ctx, seam.JobDetachCommand{CommandID: seam.NewOpaqueID(), Target: waiter, Actor: jobActor(actor)})
		if err != nil {
			a.logWith(operation, "").Warn("command not moved to the background for a message", "receipt", true, "job_id", waiter.JobID, "cause", err.Error())
		} else if admission.Waiter.State == seam.JobWaiterTransferred {
			moved = append(moved, waiter.JobID)
		}
	}
	if len(moved) > 0 {
		a.logWith(operation, "").Info("commands moved to the background for a message", "receipt", true, "moved_job_ids", moved, "sent_by", liveControlActor(actor))
	}
	return moved
}

// InputWaits reports whether a message the person typed, or a steer, waits for
// this operation's next tool boundary, and only what that boundary will take. A
// native turn has none, so nothing that waits for it is helped by moving its
// commands. The person's own input is never held by a goal.
func (a *Authority) InputWaits(operation seam.OpaqueID) bool {
	store, ok := a.store.(interface {
		PersonWaits(context.Context, seam.OpaqueID, seam.OpaqueID, seam.InboxScope) bool
	})
	a.mu.Lock()
	op := a.inFlight[operation]
	ok = ok && op != nil && !op.cancelRequested && op.binding.ExecutionMode == seam.ExecutionModeOrdinary
	a.mu.Unlock()
	if !ok {
		return false
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	return store.PersonWaits(ctx, op.conversationID, operation, seam.InboxScopeDirectOperator) ||
		store.PersonWaits(ctx, op.conversationID, operation, seam.InboxScopeAll) && !a.goalHoldsBoundary(ctx, op.conversationID)
}
