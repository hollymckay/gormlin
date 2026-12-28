package main

import (
	"context"
	"path/filepath"

	"github.com/jeffpierce/gormlin/internal/config"
	"github.com/jeffpierce/gormlin/internal/seam"
	"github.com/jeffpierce/gormlin/internal/toolperm"
	"github.com/jeffpierce/gormlin/internal/tools"
)

func captureOperatorGrantFor(reg *tools.Registry) func(context.Context, seam.OperatorGrantSnapshot) (*seam.OperatorGrantSnapshot, error) {
	return func(_ context.Context, g seam.OperatorGrantSnapshot) (*seam.OperatorGrantSnapshot, error) {
		if reg == nil {
			return nil, operatorGrantRecheckFailure("operator_grant_authority_unavailable")
		}
		a, ok := reg.PermissionAuthority().(*toolperm.Authority)
		if !ok {
			return nil, operatorGrantRecheckFailure("operator_grant_authority_unavailable")
		}
		return a.CaptureOperatorGrant(g), nil
	}
}

func checkOperatorGrantFor(authority *config.Authority, workspaces seam.ConversationWorkspaceReader, bootRoot string) func(context.Context, *seam.OperatorGrantSnapshot) error {
	return func(ctx context.Context, g *seam.OperatorGrantSnapshot) error {
		if !g.Valid() {
			return operatorGrantRecheckFailure("operator_grant_invalid")
		}
		snapshot, err := authority.Read(ctx)
		if err != nil {
			return operatorGrantRecheckFailure("operator_permissions_unavailable")
		}
		current, err := seam.ResolveConfiguredPermissionTier(config.GeneralSettingsForSnapshot(snapshot.Config), g.ConversationID, g.StandingAgentID, seam.ConfigRevisionInt(int64(snapshot.Revision)))
		narrowed, capErr := seam.NarrowPermissionTier(current.Tier, g.PermissionCeiling)
		if err != nil || capErr != nil || narrowed != g.PermissionCeiling {
			return operatorGrantRecheckFailure("operator_permission_tier_lowered")
		}
		for _, worker := range g.WorkerConstraints {
			live, workerErr := seam.ResolveConfiguredPermissionTier(config.GeneralSettingsForSnapshot(snapshot.Config), worker.ConversationID, worker.StandingAgentID, seam.ConfigRevisionInt(int64(snapshot.Revision)))
			cap, err := seam.NarrowPermissionTier(live.Tier, g.PermissionCeiling)
			if workerErr != nil || err != nil || cap != g.PermissionCeiling {
				return operatorGrantRecheckFailure("worker_lineage_permission_tier_lowered")
			}
		}
		execution := tools.ExecutionContextFrom(ctx)
		if execution.OperatorGrant != nil && execution.ConversationTarget.ConversationID != "" && execution.StandingAgentID != "" {
			child, childErr := seam.ResolveConfiguredPermissionTier(config.GeneralSettingsForSnapshot(snapshot.Config), execution.ConversationTarget.ConversationID, execution.StandingAgentID, seam.ConfigRevisionInt(int64(snapshot.Revision)))
			cap, err := seam.NarrowPermissionTier(child.Tier, execution.PermissionTier.Tier)
			if childErr != nil || err != nil || cap != execution.PermissionTier.Tier {
				return operatorGrantRecheckFailure("worker_permission_tier_lowered")
			}
		}
		if g.PermissionCeiling != seam.PermissionTierProject {
			return nil
		}
		ws, err := workspaces.ReadConversationWorkspace(ctx, g.ConversationID)
		if err != nil {
			return operatorGrantRecheckFailure("operator_workspace_unavailable")
		}
		root := ws.Path
		if root == "" {
			root = config.GeneralSettingsForSnapshot(snapshot.Config).WorkspaceRoot
		}
		if root == "" {
			root = bootRoot
		}
		if root != "" {
			canonical, e := filepath.EvalSymlinks(root)
			if e != nil {
				return operatorGrantRecheckFailure("operator_workspace_unavailable")
			}
			root = canonical
		}
		if root != g.WorkspaceRoot {
			return operatorGrantRecheckFailure("operator_workspace_changed")
		}
		return nil
	}
}

func operatorGrantRecheckFailure(cause string) error {
	return seam.TypedError{Code: "ERR-OPERATOR-GRANT-REVOKED", Phase: seam.PhaseValidation,
		Message:      "The operator’s permissions for this work changed or could not be checked. Start the work again with current permissions.",
		Presentation: seam.PresentationUserAction, UnderlyingCause: seam.UnderlyingCause{Source: "operator_grant", Type: cause}}
}
