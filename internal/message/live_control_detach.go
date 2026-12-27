package message

import (
	"context"
	"errors"
	"time"

	"github.com/jeffpierce/gormlin/internal/seam"
)

func (a *Authority) attachForegroundWaiters(ctx context.Context, actor seam.LiveControlActor, operation seam.OpaqueID, target *seam.LiveControlTarget) error {
	if a.live == nil || a.live.foreground == nil || target == nil {
		return nil
	}
	waiters, err := a.live.foreground.ListForeground(ctx, jobActor(actor), operation)
	if err != nil {
		return err
	}
	target.ForegroundWaiters = make([]seam.JobWaiterTarget, 0, len(waiters))
	for i := range waiters {
		// A fenced waiter (its deadline fired or its turn stopped) is already
		// ending its job, so it is not offered as something to move.
		if waiters[i].State == seam.JobWaiterAttached && waiters[i].FenceReason == "" {
			target.ForegroundWaiters = append(target.ForegroundWaiters, waiters[i].JobWaiterTarget)
		}
	}
	return nil
}

func jobActor(actor seam.LiveControlActor) seam.JobControlActor {
	out := seam.JobControlActor{OperationID: actor.OperationID, ToolCallID: seam.OpaqueID(actor.ToolCallID)}
	if actor.Endpoint != nil {
		out.Endpoint = *actor.Endpoint
	}
	return out
}

// pickWaiter finds the waiting command a Detach names, by waiter id when given
// and otherwise by job id, among the operation's waiters as they are now.
func pickWaiter(waiters []seam.JobWaiter, waiterID, jobID seam.OpaqueID) *seam.JobWaiter {
	for i := range waiters {
		if (waiterID != "" && waiters[i].WaiterID == waiterID) || (waiterID == "" && waiters[i].JobID == jobID) {
			return &waiters[i]
		}
	}
	return nil
}

// detachLive moves one waiting command to the background. It reads the
// operation's waiters at this moment, hands the Jobs writer the waiter it
// found, and lets that writer decide against the job's real state: nothing is
// compared against what the caller saw earlier. A command already in the
// background, already stopping or already over is a success that says so.
func (a *Authority) detachLive(ctx context.Context, req seam.LiveControlBegin, arrived time.Time) (settled seam.LiveControlCommand, err error) {
	operation := req.Target.OperationID
	a.logControlArrived(req)
	if req.WaiterID == "" && req.JobID == "" {
		return seam.LiveControlCommand{}, errors.New("detach needs the waiting command's job id or waiter id")
	}
	known, err := a.live.store.AuthorizeControl(ctx, req.Actor, operation)
	if err != nil {
		a.logWith(operation, "").Warn("live control actor refused", "receipt", true, "control_command_id", req.CommandID, "action", req.Action, "cause", err.Error())
		return seam.LiveControlCommand{}, err
	}
	if a.live.foreground == nil {
		return seam.LiveControlCommand{}, errors.New("foreground command jobs are unavailable")
	}
	waiters, err := a.live.foreground.ListForeground(ctx, jobActor(req.Actor), operation)
	if err != nil {
		a.logWith(operation, "").Warn("live control waiters unreadable", "receipt", true, "control_command_id", req.CommandID, "action", req.Action,
			"cause", err.Error(), "effect", "nothing was moved")
		return seam.LiveControlCommand{}, err
	}
	target := a.liveTargetOf(operation)
	waiter := pickWaiter(waiters, req.WaiterID, req.JobID)
	var selected *seam.JobWaiterTarget
	if waiter != nil {
		selected = &waiter.JobWaiterTarget
	}
	command := newControlCommand(req, target, selected)
	var job seam.JobRecord
	// One receipt per Detach decision, whichever branch below settles it.
	defer func() { a.logDetachDecision(req.Actor, command, selected, job, settled, err) }()
	if waiter == nil {
		a.logControlDecided(req, arrived, seam.LiveDispositionNotFound, "operation_known", known, "waiters_listed", len(waiters))
		return a.settleControl(command, noOpResult(seam.LiveDispositionNotFound, "waiter_not_found"), arrived, nil), nil
	}
	switch {
	case waiter.State == seam.JobWaiterTransferred:
		a.logControlDecided(req, arrived, seam.LiveDispositionAlreadyBackground, "job_id", waiter.JobID, "waiter_id", waiter.WaiterID)
		return a.settleControl(command, noOpResult(seam.LiveDispositionAlreadyBackground, "moved_before_detach"), arrived, nil), nil
	case waiter.State == seam.JobWaiterTerminal:
		a.logControlDecided(req, arrived, seam.LiveDispositionAlreadyEnded, "job_id", waiter.JobID, "waiter_id", waiter.WaiterID)
		return a.settleControl(command, noOpResult(seam.LiveDispositionAlreadyEnded, "job_completed_before_detach"), arrived, nil), nil
	}
	admission, detachErr := a.live.foreground.Detach(ctx, seam.JobDetachCommand{CommandID: req.CommandID, Target: *selected, Actor: jobActor(req.Actor)})
	job = admission.Job
	if detachErr != nil {
		// The Jobs gate could not authorize or establish the move. No
		// writer ran; leave the command ID available for a safe retry.
		if detachNotApplied(detachErr) {
			return seam.LiveControlCommand{}, detachErr
		}
		// The Jobs writer did not answer: whether the move happened is not
		// known, so it is recorded as uncertain with its real cause.
		result := uncertainDetach(command, &admission)
		result.Failure = liveControlFailure("job_detach", detachErr)
		return a.settleControl(command, result, arrived, nil), detachErr
	}
	result := seam.LiveControlResult{Target: command.Target}
	switch {
	case admission.Refusal != "":
		result = noOpResult(detachRefusalDisposition(admission.Refusal), detachRefusalReason(admission.Refusal))
		// A fast fence can win after authorization but before a write.
		// Keep that refusal free of job and waiter details.
		if job.JobID == "" {
			command.Waiter = nil
		}
	case admission.Waiter.State == seam.JobWaiterTransferred || admission.Action.State == seam.JobActionDetached:
		result.State, result.Disposition, result.Reason = seam.LiveControlDetached, seam.LiveDispositionActed, "transfer_receipt_observed"
	default:
		result = noOpResult(seam.LiveDispositionAlreadyEnded, "job_completed_before_detach")
	}
	if admission.Job.JobID != "" {
		result.Detach = &admission
	}
	a.logControlDecided(req, arrived, result.Disposition, "job_id", waiter.JobID, "waiter_id", waiter.WaiterID, "job_attempt_id", waiter.JobAttemptID)
	return a.settleControl(command, result, arrived, nil), nil
}

func detachNotApplied(err error) bool {
	var typed seam.TypedError
	return errors.As(err, &typed) && typed.Code == seam.CodeJobDetachNotApplied
}

func detachRefusalDisposition(refusal seam.JobDetachRefusal) string {
	switch refusal {
	case seam.JobDetachRefusedMoved:
		return seam.LiveDispositionAlreadyBackground
	case seam.JobDetachRefusedCancel, seam.JobDetachRefusedDeadline:
		// A deadline can bar the move before its watcher has issued a stop.
		// Keep the precise reason; only a terminal observation proves an end.
		return seam.LiveDispositionAlreadyStopping
	default:
		return seam.LiveDispositionAlreadyEnded
	}
}

func detachRefusalReason(refusal seam.JobDetachRefusal) string {
	switch refusal {
	case seam.JobDetachRefusedDeadline:
		return "execution_deadline_before_detach"
	case seam.JobDetachRefusedShutdown:
		return "shutdown_before_detach"
	case seam.JobDetachRefusedMoved:
		return "moved_before_detach"
	default:
		return "cancel_before_detach"
	}
}

func uncertainDetach(command seam.LiveControlCommand, admission ...*seam.JobDetachAdmission) seam.LiveControlResult {
	result := seam.LiveControlResult{State: seam.LiveControlInterrupted, Target: command.Target, Reason: "detach_outcome_not_observed"}
	if len(admission) > 0 && admission[0] != nil && admission[0].Job.JobID != "" {
		result.Detach = admission[0]
	}
	return result
}
