package message

import (
	"context"
	"errors"
	"path/filepath"

	"github.com/jeffpierce/gormlin/internal/seam"
	"github.com/jeffpierce/gormlin/internal/workspace"
)

var errHelperGrantMissing = errors.New("helper has no saved operator grant")

func (op *opState) assignedWorktree() string {
	if op.operatorGrant == nil {
		return ""
	}
	return op.operatorGrant.ExecutionWorkspaceRoot
}

func (a *Authority) admitOperatorGrant(ctx context.Context, cmd seam.SendCommand, tier *seam.ResolvedPermissionTier, selected *seam.AcceptedWorkspace) (*seam.OperatorGrantSnapshot, error) {
	var principal seam.OpaqueID
	if cmd.Origin != nil {
		principal = cmd.Origin.Endpoint.PrincipalID
		if work := cmd.Origin.Work; work != nil && principal == "" {
			principal = work.Producer.PrincipalID
		}
	}
	saved := cmd.OperatorGrant
	if a.readDelegatedGrant != nil {
		retained, delegated, err := a.readDelegatedGrant(ctx, cmd)
		if err != nil {
			return nil, err
		}
		if delegated {
			if retained == nil {
				return nil, errHelperGrantMissing
			}
			saved = retained // the saved helper assignment is the grant; a copy on the command is not compared
		} else if saved != nil || isChildDispatch(cmd) {
			return nil, errHelperGrantMissing
		}
	}
	if saved != nil {
		if cmd.Origin == nil || !saved.Valid() || (a.readDelegatedGrant == nil && cmd.OperatorGrant != nil && cmd.Origin.Work == nil) {
			return nil, errors.New("retained helper grant is invalid for this command")
		}
		grant := saved.Clone()
		cap, err := seam.NarrowPermissionTier(grant.PermissionCeiling, tier.Tier)
		if err != nil {
			return nil, err
		}
		grant.PermissionCeiling = cap
		worker := seam.OperatorWorkerConstraint{ConversationID: cmd.ConversationID, StandingAgentID: cmd.StandingAgentID, Ceiling: cap}
		lineage := grant.WorkerConstraints
		if n := len(lineage); n > 0 && lineage[n-1].ConversationID == worker.ConversationID && lineage[n-1].StandingAgentID == worker.StandingAgentID {
			lineage[n-1] = worker
		} else {
			grant.WorkerConstraints = append(lineage, worker)
		}
		if tier.Tier != cap {
			*tier = grant.PermissionTier
			tier.Tier = cap
		}
		if cap != seam.PermissionTierFull {
			// Changing the helper's destination workspace cannot grant a new
			// write root. Missing roots remain empty (no project writes or exec).
			root := grant.ExecutionWorkspaceRoot
			if root == "" {
				root = grant.WorkspaceRoot
			}
			*selected = seam.AcceptedWorkspace{ConversationID: cmd.ConversationID, Source: "operation", Path: root}
			if selected.Path != "" {
				if err := workspace.ValidatePath(selected.Path); err != nil {
					return nil, err
				}
				canonical, err := filepath.EvalSymlinks(selected.Path)
				if err != nil {
					return nil, err
				}
				if canonical != selected.Path {
					return nil, errors.New("saved helper workspace now resolves to a different path")
				}
			}
		}
		return grant, nil
	}
	if a.captureOperatorGrant == nil {
		return nil, nil
	}
	if isChildDispatch(cmd) {
		return nil, errHelperGrantMissing
	}
	if principal == "" {
		return nil, nil // Local test/synthetic turns without a trusted host endpoint have no delegable grant.
	}
	root := selected.Path
	if root != "" {
		canonical, err := filepath.EvalSymlinks(root)
		if err != nil {
			return nil, err
		}
		root = canonical
	}
	captured, err := a.captureOperatorGrant(ctx, seam.OperatorGrantSnapshot{
		PrincipalID: principal, ConversationID: cmd.ConversationID, StandingAgentID: cmd.StandingAgentID,
		PermissionTier: *tier, PermissionCeiling: tier.Tier, WorkspaceRoot: root,
	})
	if err != nil {
		return nil, err
	}
	return captured.Clone(), nil
}

func isChildDispatch(cmd seam.SendCommand) bool {
	return cmd.Origin != nil && cmd.Origin.Work != nil && cmd.Origin.Work.OriginKind == "child"
}

func unavailableDelegatedGrantReader(context.Context, seam.SendCommand) (*seam.OperatorGrantSnapshot, bool, error) {
	return nil, false, errors.New("saved conversation grant authority unavailable")
}

func operatorGrantFailure(err error) seam.TypedError {
	cause := "operator_grant_refused"
	message := "The saved operator permissions no longer allow this work. Check its access and start it again."
	if errors.Is(err, errHelperGrantMissing) {
		cause = "operator_grant_missing"
		message = "This helper has no saved operator permissions. Start it again from its parent."
	}
	var refusal seam.TypedError
	if errors.As(err, &refusal) {
		return refusal
	}
	return seam.TypedError{Code: seam.CodePolicyUnavailable, Phase: seam.PhaseValidation,
		Retryability: seam.RetryNever, Fallback: seam.FallbackNever, Resumption: seam.ResumptionNone,
		Presentation: seam.PresentationUserAction, Message: message,
		UnderlyingCause: seam.UnderlyingCause{Source: "message.operator_grant", Type: cause, Message: err.Error()}}
}

// checkWorkOperatorGrant is for delegated work, whose grant names the chat that
// started it. A chat's own message is not refused because its access or folder
// changed after it was sent.
func (a *Authority) checkWorkOperatorGrant(ctx context.Context, job *dispatchJob) *seam.TypedError {
	if job.op.operatorGrant == nil || job.op.operatorGrant.ConversationID == job.op.conversationID {
		return nil
	}
	if a.checkOperatorGrant == nil {
		failure := operatorGrantFailure(errors.New("operator grant recheck authority unavailable"))
		return &failure
	}
	if err := a.checkOperatorGrant(ctx, job.op.operatorGrant.Clone()); err != nil {
		failure := operatorGrantFailure(err)
		return &failure
	}
	return nil
}
