package message

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/jeffpierce/gormlin/internal/seam"
)

// slowGoalCapture is how long goal capture may take before it is reported.
const slowGoalCapture = 500 * time.Millisecond

func (a *Authority) captureGoalExecution(ctx context.Context, job *dispatchJob, log *slog.Logger) {
	started, stages := time.Now(), map[string]int64{}
	// Deferred before the related-goal read so its time is in the total. One line says which stage a slow capture
	// waited in (the goal store reads below are in-memory/file reads of the goals, never behind a goal write).
	defer func() {
		if total := time.Since(started); total >= slowGoalCapture {
			log.Warn("message: goal capture slow", "decision_point", "goal_snapshot_capture", "operation_id", job.op.operationID, "total_ms", total.Milliseconds(),
				"control_events_ms", stages["control_events"], "snapshot_ms", stages["snapshot"], "admissions_ms", stages["admissions"],
				"effect", "the first provider request of this operation waited this long for goal capture")
		}
	}()
	defer a.captureRelatedGoalContext(ctx, job, log)
	if a.goalExecutions == nil {
		return
	}
	cmd := job.cmd
	principal := seam.OpaqueID("")
	if cmd.Origin != nil {
		principal = cmd.Origin.Endpoint.PrincipalID
	}
	request := seam.GoalExecutionCapture{OperationID: job.op.operationID, PrincipalID: principal,
		StandingAgentID: cmd.StandingAgentID, ConversationID: cmd.ConversationID, WorkRole: "primary"}
	request.WorkRole, request.InheritedParentOperationID, request.InheritedWorkOriginID = goalWorkAttribution(cmd.Origin)
	if cmd.Origin != nil && cmd.Origin.Work != nil && cmd.Origin.Work.Producer.Kind == "dag.run" {
		// A Jobs worker belongs to the goal its run was submitted under; a run
		// with no goal to name leaves the worker's turn outside every goal.
		reader := a.dagGoalSourceReader()
		if reader == nil {
			return
		}
		source, sourceErr := reader.ReadDAGGoalSource(ctx, seam.DAGWorkerIdentity{OperationID: job.op.operationID,
			StandingAgentID: cmd.StandingAgentID, ConfigRevision: job.op.configRevision, Origin: *cmd.Origin})
		if sourceErr != nil {
			return
		}
		request.WorkRole, request.DAGSource = "delegated", &source
	}
	if cmd.Origin != nil && cmd.Origin.Work != nil && request.WorkRole == "" {
		return
	}
	if a.goalContinuations != nil {
		goalIDs := map[seam.OpaqueID]struct{}{}
		stage := time.Now()
		events, err := a.goalInboxControlEvents(ctx, job)
		stages["control_events"] = time.Since(stage).Milliseconds()
		if err != nil {
			job.op.goalCaptureErr = err // logged once, with its cause, where the request is sent
			return
		}
		for _, event := range events {
			goalIDs[event.GoalID] = struct{}{}
		}
		job.op.goalControlEvents = events
		for goalID := range goalIDs {
			request.AmbiguousExplicitGoalIDs = append(request.AmbiguousExplicitGoalIDs, goalID)
		}
		if len(request.AmbiguousExplicitGoalIDs) == 1 {
			request.ExplicitGoalID = request.AmbiguousExplicitGoalIDs[0]
			request.AmbiguousExplicitGoalIDs = nil
		} else if request.WorkRole != "delegated" {
			request.ExplicitGoalID = ""
		} else {
			request.AmbiguousExplicitGoalIDs = nil
		}
	}
	stage := time.Now()
	reply, err := a.goalExecutions.CaptureGoalExecution(ctx, request)
	stages["snapshot"] = time.Since(stage).Milliseconds()
	if goalID, state, held := seam.GoalNotActiveOf(err); held {
		// The goal is paused, stopped or out of budget: holding its new work is
		// the product's rule, not a fault.
		job.op.goalCaptureErr = err
		log.Info("message: operation held until its goal is resumed", "receipt", true, "decision_point", "goal_snapshot_capture",
			"goal_id", goalID, "goal_state", state, "work_role", request.WorkRole, "parent_operation_id", request.InheritedParentOperationID,
			"work_origin_id", request.InheritedWorkOriginID, "effect", "no provider request is sent; the work waits for the goal to be resumed")
		return
	}
	if err != nil {
		job.op.goalCaptureErr = err // logged once, with its cause, where the request is sent
		return
	}
	if reply.Selected {
		snapshot := reply.Snapshot
		job.op.goalExecution = &snapshot
		a.deriveGoalTitle(ctx, cmd, snapshot, log)
		capAgentGoalTier(job.op, snapshot, log)
	}
	stage = time.Now()
	err = a.retainGoalControlAdmissions(ctx, job, reply)
	stages["admissions"] = time.Since(stage).Milliseconds()
	if err != nil {
		job.op.goalCaptureErr = err
		log.Warn("message: goal control admission unavailable", "effect", "goal control is not admitted for this operation", "decision_point", "goal_control_capture", "cause_type", fmt.Sprintf("%T", err))
		return
	}
	log.Info("message: goal operation snapshot captured", "decision_point", "goal_snapshot_capture", "selected", reply.Selected,
		"reason", reply.Reason, "goal_id", reply.Snapshot.GoalID, "goal_revision", reply.Snapshot.GoalRevision,
		"work_role", request.WorkRole, "parent_operation_id", request.InheritedParentOperationID,
		"work_origin_id", request.InheritedWorkOriginID, "invocation_standing_agent_id", request.StandingAgentID,
		"goal_owner_standing_agent_id", reply.Snapshot.StandingAgentID)
}

func goalWorkAttribution(origin *seam.AcceptedOrigin) (string, seam.OpaqueID, seam.OpaqueID) {
	if origin == nil || origin.Work == nil {
		return "primary", "", ""
	}
	switch origin.Work.OriginKind {
	case "child":
		// The child admission has its own origin operation. Its authenticated
		// message producer names the actual parent provider operation.
		if origin.Work.Producer.Kind != seam.MessageWorkProducerKind || origin.Work.Producer.ResourceID == "" {
			return "", "", ""
		}
		return "delegated", origin.Work.Producer.ResourceID, origin.Work.WorkOriginID
	case "wake":
		// Wake work remains primary; its exact goal continuation attribution,
		// when present, is resolved from the host-owned inbox batch below.
		return "primary", "", ""
	default:
		return "", "", ""
	}
}

// deriveGoalTitle uses the accepted snapshot's objective, after goal capture
// has selected it. Title persistence is optional and cannot block dispatch.
func (a *Authority) deriveGoalTitle(ctx context.Context, cmd seam.SendCommand, snapshot seam.GoalExecutionSnapshot, log *slog.Logger) {
	writer, ok := a.store.(seam.PendingConversationTitleWriter)
	if !ok {
		return
	}
	principal := seam.OpaqueID("")
	if cmd.Origin != nil {
		principal = cmd.Origin.Endpoint.PrincipalID
	}
	coordinate := seam.ConversationCoordinate{ConversationID: cmd.ConversationID, StandingAgentID: cmd.StandingAgentID}
	changed, err := writer.DerivePendingConversationTitle(ctx, principal, coordinate, seam.TextContent(snapshot.Spec.Objective))
	if err != nil {
		log.Warn("message: goal-derived title unavailable", "effect", "the conversation keeps its existing title", "decision_point", "goal_title_derivation", "conversation_id", cmd.ConversationID, "cause_type", fmt.Sprintf("%T", err))
		return
	}
	log.Info("message: goal-derived title considered", "decision_point", "goal_title_derivation", "conversation_id", cmd.ConversationID, "changed", changed)
}

func (a *Authority) goalCommands() seam.GoalAuthority { return a.goals }

func goalHumanSource(job *dispatchJob, latest seam.OpaqueID) seam.OpaqueID {
	if job == nil {
		return ""
	}
	isHumanInput := func(item seam.InboxItem) bool {
		return item.Origin == "operator" || item.EditedBy != ""
	}
	for _, item := range job.cmd.InboxBatch {
		if item.ItemID == latest && isHumanInput(item) {
			return item.ItemID
		}
	}
	if job.cmd.Origin == nil || job.cmd.Origin.Kind != "local-gui" || job.cmd.Origin.Work != nil {
		return ""
	}
	if latest != "" {
		// This ID is only set from the host's delivered operator inbox observer
		// or the current local-GUI message, not from model/tool arguments.
		return latest
	}
	if job.cmd.Origin.InboxOperator == nil {
		return job.cmd.MessageID
	}
	// Inbox delivery stamps operator authorship on each source item. The
	// latest-human marker is published after dispatch for observers, but tool
	// provenance is captured earlier while the first provider request is built.
	// Fall back to the newest host-stamped operator item in this exact batch.
	for i := len(job.cmd.InboxBatch) - 1; i >= 0; i-- {
		if isHumanInput(job.cmd.InboxBatch[i]) {
			return job.cmd.InboxBatch[i].ItemID
		}
	}
	return ""
}

// terminalGoalExecution is the goal snapshot an operation's boundary observes:
// the one captured at dispatch, or, when a goal_create tool call in this
// operation made the goal, the one the goal owner adopted it under.
func (a *Authority) terminalGoalExecution(op *opState) *seam.GoalExecutionSnapshot {
	if op.goalExecution != nil || a.goalExecutions == nil {
		return op.goalExecution
	}
	reply, err := a.goalExecutions.GoalExecutionForOperation(context.Background(), op.operationID)
	if err != nil {
		a.logWith(op.operationID, op.traceID).Warn("message: goal adoption unreadable at the boundary", "effect", "this operation's boundary is not observed for a goal it created",
			"decision_point", "goal_continuation", "cause_type", typedCauseType(err), "cause", err.Error())
		return nil
	}
	if !reply.Selected {
		return nil
	}
	a.logWith(op.operationID, op.traceID).Info("message: goal created by this operation observed at its boundary", "decision_point", "goal_continuation",
		"goal_id", reply.Snapshot.GoalID, "goal_revision", reply.Snapshot.GoalRevision, "work_role", reply.Snapshot.WorkRole)
	return &reply.Snapshot
}
