package message

import (
	"context"
	"github.com/jeffpierce/gormlin/internal/seam"
	"github.com/jeffpierce/gormlin/internal/tools"
	"github.com/jeffpierce/gormlin/internal/workspace"
)

func dispatchToolContext(a *Authority, job *dispatchJob) (context.Context, context.CancelCauseFunc) {
	return dispatchToolContextOn(dispatchParent(job), a, job)
}

func dispatchToolContextOn(parent context.Context, a *Authority, job *dispatchJob) (context.Context, context.CancelCauseFunc) {
	cmd := job.cmd
	origin := tools.Origin{Kind: "local-gui", ID: string(cmd.ConversationID)}
	var accepted *seam.AcceptedOrigin
	if cmd.Origin != nil {
		value := *cmd.Origin
		accepted = &value
		origin.Kind = value.Kind
		origin.ID = string(value.AttachmentID)
		if value.Work != nil {
			// Trusted work has no GUI attachment. Keep the real work origin as
			// the tool identity instead of manufacturing a page coordinate.
			origin.Kind = "work"
			origin.ID = string(value.Work.WorkOriginID)
		}
		if origin.ID == "" {
			origin.ID = string(value.ConversationID)
		}
	}
	ctx, cancel := context.WithCancelCause(tools.WithOrigin(parent, origin))
	if job.latestHumanInputID() == "" && cmd.Origin != nil && cmd.Origin.Kind == "local-gui" && cmd.Origin.InboxOperator == nil {
		job.setLatestHumanInputID(cmd.MessageID)
	}
	latestHumanInput := job.humanInput().load // not a closure over job: see humanInputMark
	if job.op.workspaceRoot != "" {
		ctx = workspace.Override(ctx, job.op.workspaceRoot)
	}
	// The Palace writer stamp: Kind is the origin kind, Principal is the
	// standing agent (NOT Origin.ID), OperationID is this operation. The exact
	// attempt, model and route are completed per call (tools.WithCallWriter).
	writer := seam.WriterStamp{Kind: origin.Kind, Principal: string(cmd.StandingAgentID), OperationID: string(job.op.operationID)}
	personalDatabase := ""
	explicitPersonalDatabase := ""
	if job.agentDefinition != nil && job.agentDefinition.Database != nil && *job.agentDefinition.Database != "" {
		personalDatabase = *job.agentDefinition.Database
		explicitPersonalDatabase = personalDatabase
	} else if job.agentDefinition != nil && job.agentDefinition.Standing {
		// Preserve the exact intended scope even when first-use creation fails;
		// an unavailable personal database must never become the global default.
		personalDatabase = seam.AgentPersonalDatabaseName(cmd.StandingAgentID)
	}
	authority, _ := a.standingAgents.(seam.StandingAgentAuthorityReader)
	ctx = tools.WithExecutionContext(ctx, tools.ExecutionContext{StandingAgentAuthority: authority,
		IsDelegatedConversation: a.delegatedConversationReader(cmd.ConversationID), OperationID: job.op.operationID,
		ConfigRevision: job.op.configRevision, PermissionTier: job.op.permissionTier, OperatorGrant: job.op.operatorGrant.Clone(),
		CurrentAccess:  a.accessNow(job.op),
		AcceptedOrigin: accepted, StandingAgentID: cmd.StandingAgentID, AcceptedAt: job.acceptedAt, OperationDone: ctx.Done(), EnterTool: a.enterTool(job.op), ParkForOperator: a.parkRunningTool(job.op), Sample: a.sampleDuringTurn(ctx, job),
		LatestHumanInput: latestHumanInput, Writer: writer, PersonalPalaceDatabase: personalDatabase,
		ExplicitPersonalPalaceDatabase: explicitPersonalDatabase, WorkspaceRoot: job.op.workspaceRoot,
		GoalExecution: job.op.goalExecution, HumanSourceMessageID: goalHumanSource(job, latestHumanInput()),
		GoalAuthority: a.goalCommands(), Admitted: job.admitted, ConversationTarget: seam.ConversationCoordinate{ConversationID: cmd.ConversationID,
			StandingAgentID: cmd.StandingAgentID, HeadID: cmd.ConversationHeadID, Generation: cmd.ExpectedConversationGeneration}})
	ctx = seam.WithWriter(ctx, writer)
	a.logWith(job.op.operationID, job.op.traceID).Debug("message: palace writer stamp built",
		"decision_point", "palace_writer_stamp", "writer_kind", writer.Kind, "principal", writer.Principal,
		"origin_id", origin.ID, "decision", "principal_is_standing_agent_not_origin_id")
	return ctx, cancel
}

func (a *Authority) delegatedConversationReader(id seam.OpaqueID) func(context.Context) (bool, error) {
	reader, ok := a.store.(interface {
		IsDelegatedConversation(context.Context, seam.OpaqueID) (bool, error)
	})
	if !ok {
		return nil
	}
	return func(ctx context.Context) (bool, error) { return reader.IsDelegatedConversation(ctx, id) }
}
