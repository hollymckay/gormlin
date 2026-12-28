package message

import (
	"context"

	"github.com/jeffpierce/gormlin/internal/diag"
	"github.com/jeffpierce/gormlin/internal/seam"
	"github.com/jeffpierce/gormlin/internal/tools"
)

// currentAccess is the access and folder a running turn has now. Each tool call
// and each model request reads it, so a person who changes either while the turn
// runs changes the turn. The chat's own turn has what the chat has. A helper or
// a Jobs worker has the narrower of what it was given and what the chat that
// started it has now, and keeps the folder it was given.
func (a *Authority) currentAccess(op *opState) (tools.Access, error) {
	ctx := diag.ContextWithUnit(context.Background(), op.turn)
	access := tools.Access{Tier: op.permissionTier, WorkspaceRoot: op.workspaceRoot, Grant: op.operatorGrant.Clone()}
	revision, settings, err := a.admissionConfiguration(ctx)
	if err != nil {
		return access, err
	}
	if grant := access.Grant; grant != nil && grant.ConversationID != op.conversationID {
		chats := append([]seam.OperatorWorkerConstraint{
			{ConversationID: grant.ConversationID, StandingAgentID: grant.StandingAgentID},
			{ConversationID: op.conversationID, StandingAgentID: op.standingAgentID},
		}, grant.WorkerConstraints...)
		for _, chat := range chats {
			live, err := seam.ResolveConfiguredPermissionTier(settings, chat.ConversationID, chat.StandingAgentID, revision)
			if err != nil {
				return access, err
			}
			if access.Tier.Tier, err = seam.NarrowPermissionTier(access.Tier.Tier, live.Tier); err != nil {
				return access, err
			}
		}
		grant.PermissionCeiling = access.Tier.Tier
		return access, nil
	}
	if access.Tier, err = seam.ResolveConfiguredPermissionTier(settings, op.conversationID, op.standingAgentID, revision); err != nil {
		return access, err
	}
	if set, capped := agentGoalTier(op.goalExecution); capped {
		if access.Tier.Tier, err = seam.NarrowPermissionTier(access.Tier.Tier, set); err != nil {
			return access, err
		}
	}
	if op.workspaceSource != "operation" {
		selected, err := admittedWorkspace(ctx, settings, a.workspaceRoot, a.workspaceReader, op.conversationID)
		if err != nil {
			// The folder is gone. The turn keeps the one it had; a tool that needs it says that it does not exist.
			a.logWith(op.operationID, op.traceID).Warn("message: the chat's folder is unavailable", "receipt", true,
				"conversation_id", op.conversationID, "cause", err.Error(), "effect", "the running turn keeps the folder it had")
		} else {
			access.WorkspaceRoot = selected.Path
		}
	}
	if access.Grant != nil {
		access.Grant, err = a.captureOwnGrant(ctx, access.Grant.PrincipalID, op.conversationID, op.standingAgentID, access.Tier, access.WorkspaceRoot)
	}
	return access, err
}

// useCurrentAccess gives the next model request the access and folder the turn
// has now, so the model is told what its tools will do.
func (a *Authority) useCurrentAccess(job *dispatchJob, req *seam.DispatchRequest) error {
	access, err := a.currentAccess(job.op)
	if err == nil {
		req.PermissionTier, req.WorkspaceRoot = access.Tier, access.WorkspaceRoot
	}
	return err
}

// accessNow holds the operation, not its job: a background command keeps the
// tool context after the turn.
func (a *Authority) accessNow(op *opState) func() (tools.Access, error) {
	return func() (tools.Access, error) { return a.currentAccess(op) }
}
