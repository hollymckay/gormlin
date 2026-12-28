package message

import (
	"context"

	"github.com/jeffpierce/gormlin/internal/diag"
	"github.com/jeffpierce/gormlin/internal/seam"
	"github.com/jeffpierce/gormlin/internal/tools"
	"github.com/jeffpierce/gormlin/internal/workspace"
)

// currentAccess is the access and folder a running turn has now. Each tool call
// and each model request reads it, so a person who changes either while the turn
// runs changes the turn. The chat's own turn has what the chat has. A helper or
// a Jobs worker has the narrowest of what it was given, what the chats above it
// have now and what its own chat has now, and keeps the folder it was given.
func (a *Authority) currentAccess(op *opState) (tools.Access, error) {
	ctx := diag.ContextWithUnit(context.Background(), op.turn)
	access := tools.Access{WorkspaceRoot: op.workspaceRoot}
	revision, settings, err := a.admissionConfiguration(ctx)
	if err != nil {
		return access, err
	}
	if access.Tier, err = seam.ResolveConfiguredPermissionTier(settings, op.conversationID, op.standingAgentID, revision); err != nil {
		return access, err
	}
	helper := op.operatorGrant != nil && op.operatorGrant.ConversationID != op.conversationID
	if helper {
		if access.Grant, err = a.givenGrant(ctx, op); err != nil {
			return access, err
		}
		chats := append([]seam.OperatorWorkerConstraint{
			{ConversationID: access.Grant.ConversationID, StandingAgentID: access.Grant.StandingAgentID},
		}, access.Grant.WorkerConstraints...)
		for _, chat := range chats {
			live, err := seam.ResolveConfiguredPermissionTier(settings, chat.ConversationID, chat.StandingAgentID, revision)
			if err != nil {
				return access, err
			}
			if access.Grant.PermissionCeiling, err = seam.NarrowPermissionTier(access.Grant.PermissionCeiling, live.Tier); err != nil {
				return access, err
			}
		}
		if err = inheritGrant(access.Grant, op.conversationID, op.standingAgentID, &access.Tier); err != nil {
			return access, err
		}
	}
	if set, capped := agentGoalTier(op.goalExecution); capped {
		if access.Tier.Tier, err = seam.NarrowPermissionTier(access.Tier.Tier, set); err != nil {
			return access, err
		}
	}
	if !helper && op.workspaceSource != "operation" {
		selected, err := admittedWorkspace(ctx, settings, a.workspaceRoot, a.workspaceReader, op.conversationID)
		if selected.Path == "" && err != nil {
			access.FolderError = err // which folder the person chose is not known: no tool works in the old one
		} else {
			access.WorkspaceRoot = selected.Path
		}
	}
	if access.FolderError == nil && access.WorkspaceRoot != "" {
		access.FolderError = workspace.ValidatePath(access.WorkspaceRoot)
	}
	if helper {
		access.Grant.PermissionCeiling = access.Tier.Tier
	} else if op.operatorGrant != nil {
		access.Grant, err = a.captureOwnGrant(ctx, op.operatorGrant.PrincipalID, op.conversationID, op.standingAgentID, access.Tier, access.WorkspaceRoot)
	}
	return access, err
}

// givenGrant is what a helper was given when it was started. The operation's
// own copy is already narrowed to what the helper's chat had when its turn began.
func (a *Authority) givenGrant(ctx context.Context, op *opState) (*seam.OperatorGrantSnapshot, error) {
	if a.readDelegatedGrant != nil {
		given, _, err := a.readDelegatedGrant(ctx, seam.SendCommand{ConversationID: op.conversationID})
		if err != nil {
			return nil, err
		}
		if given != nil {
			return given.Clone(), nil
		}
	}
	return op.operatorGrant.Clone(), nil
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
