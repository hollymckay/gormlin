package message

import (
	"time"

	"github.com/jeffpierce/gormlin/internal/seam"
)

// logDetachDecision ties one Detach (shown to the person as "Run in
// background") to the command job and the tool call that waited on it: the
// turn's operation, the tool call id the job was started by, the job, the
// outcome and how long the command had been running. It never logs command
// text or output.
func (a *Authority) logDetachDecision(actor seam.LiveControlActor, command seam.LiveControlCommand, selected *seam.JobWaiterTarget, job seam.JobRecord, settled seam.LiveControlCommand, err error) {
	notApplied := err != nil && detachNotApplied(err)
	outcome, reason := "unsettled", ""
	if settled.Result != nil {
		outcome, reason = settled.Result.State, settled.Result.Reason
	} else if notApplied {
		outcome, reason = seam.LiveControlRefused, typedCauseType(err)
	}
	fields := []any{"receipt", true, "control_command_id", command.CommandID, "actor", detachActorKind(actor),
		"outcome", outcome, "reason", reason}
	if selected != nil {
		fields = append(fields, "job_id", selected.JobID, "job_attempt_id", selected.JobAttemptID, "waiter_id", selected.WaiterID)
	}
	if job.Producer.ToolCallID != "" {
		fields = append(fields, "tool_call_id", job.Producer.ToolCallID)
	}
	if !job.CreatedAt.IsZero() {
		fields = append(fields, "command_elapsed_ms", time.Since(job.CreatedAt).Milliseconds())
	}
	log := a.logWith(command.Target.OperationID, command.Target.TraceID)
	if notApplied {
		log.Info("foreground command background move not applied", append(fields, "code", seam.CodeJobDetachNotApplied, "recorded", false)...)
		return
	}
	if err != nil {
		log.Warn("foreground command background move unsettled", append(fields, "cause", err.Error())...)
		return
	}
	log.Info("foreground command background move", fields...)
}

// detachActorKind names who asked: the person through a surface, or an agent
// through its worker control tool.
func detachActorKind(actor seam.LiveControlActor) string {
	if actor.Endpoint != nil {
		return "operator"
	}
	return "agent"
}
