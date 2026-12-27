package message

import (
	"context"
	"time"

	"github.com/jeffpierce/gormlin/internal/seam"
)

// A control acts first and is recorded after. These helpers build the
// command the host settles with, log the decision and the effect with their
// elapsed time, and write the retained record once the effect is done. The
// record is for audit and history: it never gates the effect and its failure
// is logged with its real cause, not turned into a refusal.

// liveTargetOf is the live owner's coordinates for the record, read without a
// provider call. An operation with no live registration records only its id.
func (a *Authority) liveTargetOf(operation seam.OpaqueID) seam.LiveControlTarget {
	a.mu.Lock()
	defer a.mu.Unlock()
	if v := a.live.invocations[operation]; v != nil {
		return cloneLiveControlTarget(v.target)
	}
	return seam.LiveControlTarget{OperationID: operation}
}

func newControlCommand(req seam.LiveControlBegin, target seam.LiveControlTarget, waiter *seam.JobWaiterTarget) seam.LiveControlCommand {
	now := time.Now().UTC()
	return seam.LiveControlCommand{OperationID: seam.NewOpaqueID(), TraceID: seam.NewOpaqueID(), CommandID: req.CommandID, ReceiptID: seam.NewOpaqueID(),
		Action: req.Action, Waiter: waiter, Actor: req.Actor, OriginalActor: req.Actor, Target: target, CreatedAt: now, UpdatedAt: now}
}

func (a *Authority) logControlArrived(req seam.LiveControlBegin) {
	a.logWith(req.Target.OperationID, "").Info("live control request arrived", "receipt", true, "control_command_id", req.CommandID,
		"action", req.Action, "actor", detachActorKind(req.Actor), "job_id", req.JobID, "waiter_id", req.WaiterID)
}

func (a *Authority) logControlDecided(req seam.LiveControlBegin, arrived time.Time, disposition string, fields ...any) {
	a.logWith(req.Target.OperationID, "").Info("live control decided", append([]any{"receipt", true, "control_command_id", req.CommandID,
		"action", req.Action, "disposition", disposition, "decided_ms", time.Since(arrived).Milliseconds()}, fields...)...)
}

// settleControl stamps the finished result on the command, logs the effect
// with the time since the request arrived, and starts the after-the-fact
// record. after runs once the record exists (a Stop then watches for the end
// of the turn and enriches the record).
func (a *Authority) settleControl(command seam.LiveControlCommand, result seam.LiveControlResult, arrived time.Time, after func(seam.LiveControlCommand)) seam.LiveControlCommand {
	result.Target = command.Target
	result.FinishedAt = time.Now().UTC()
	command.State, command.UpdatedAt, command.Result = result.State, result.FinishedAt, &result
	log := a.logWith(command.Target.OperationID, command.TraceID)
	if result.Failure != nil {
		log.Warn("live control failure observed", "receipt", true, "control_command_id", command.CommandID, "source", result.Failure.Source,
			"cause_type", result.Failure.Code, "cause", result.Failure.Message)
	}
	log.Info("live control effect done", "receipt", true, "control_command_id", command.CommandID, "action", command.Action,
		"disposition", result.Disposition, "state", result.State, "reason", result.Reason, "local_cancel_requested", result.LocalCancellationRequested,
		"issued", result.Issued, "acknowledged", result.Acknowledged, "terminal_observed", result.TerminalObserved, "elapsed_ms", time.Since(arrived).Milliseconds())
	a.live.controlWG.Add(1)
	go func() {
		defer a.live.controlWG.Done()
		started := time.Now()
		if err := a.live.store.Record(context.Background(), command); err != nil {
			log.Warn("live control record failed", "receipt", true, "control_command_id", command.CommandID, "cause", err.Error(),
				"effect", "the control already took effect; only its retained receipt is missing")
			return
		}
		log.Info("live control recorded", "receipt", true, "control_command_id", command.CommandID, "record_ms", time.Since(started).Milliseconds())
		if after != nil {
			after(command)
		}
	}()
	return command
}

// noOpResult is a repeat or a control with nothing left to act on: a success
// whose disposition says what the host found.
func noOpResult(disposition, reason string) seam.LiveControlResult {
	state := seam.LiveControlAlreadyDone
	if disposition == seam.LiveDispositionNotFound || disposition == seam.LiveDispositionNotApplied {
		state = seam.LiveControlRefused
	}
	return seam.LiveControlResult{State: state, Disposition: disposition, NoEffect: true, Reason: reason}
}
