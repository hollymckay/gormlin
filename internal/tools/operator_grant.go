package tools

import (
	"context"

	"github.com/jeffpierce/gormlin/internal/askuser"
	"github.com/jeffpierce/gormlin/internal/seam"
	"github.com/jeffpierce/gormlin/internal/toolperm"
)

type operatorGrantAuthority interface {
	EvaluateCombinedOperatorGrant(context.Context, *seam.OperatorGrantSnapshot, toolperm.Request, toolperm.Verdict) toolperm.Verdict
}

type exactEffectAuthority interface {
	ApproveExactly(context.Context, askuser.Identity, toolperm.ExactEffect, func(context.Context) error) error
}

func operatorGrantRefused() error {
	return seam.TypedError{Code: "ERR-OPERATOR-GRANT-REVOKED", Phase: seam.PhaseValidation,
		Message:         "The operator’s permission for this work changed or is unavailable. No action was taken.",
		UnderlyingCause: seam.UnderlyingCause{Source: "internal/tools", Type: "operator_grant_unavailable"},
		Presentation:    seam.PresentationUserAction}
}

func inheritedVerdict(ctx context.Context, e ExecutionContext, a PermissionAuthority, req toolperm.Request, v toolperm.Verdict) toolperm.Verdict {
	if e.OperatorGrant == nil || v.Outcome == toolperm.Deny {
		return v
	}
	grants, ok := a.(operatorGrantAuthority)
	if !ok {
		return toolperm.Verdict{Outcome: toolperm.Deny, Source: "operator_grant_unavailable", Reason: "The operator’s permissions could not be checked. No action was taken."}
	}
	return grants.EvaluateCombinedOperatorGrant(ctx, e.OperatorGrant, req, v)
}

// CheckExecutionOperatorGrant rechecks the actual host-admitted tool request
// just before a deferred launch or a covered external effect.
func CheckExecutionOperatorGrant(ctx context.Context) error {
	if recheck := ExecutionContextFrom(ctx).RecheckActionPermission; recheck != nil {
		return recheck(ctx)
	}
	return nil
}

func (r *Registry) actionPermissionRecheck(ctx context.Context, e ExecutionContext, req toolperm.Request, boundID string) func(context.Context) error {
	r.mu.RLock()
	a := r.permission
	r.mu.RUnlock()
	var baseline toolperm.Verdict
	if a != nil {
		baseline = inheritedVerdict(ctx, e, a, req, a.Evaluate(req))
	}
	return func(c context.Context) error {
		if a != nil {
			live := inheritedVerdict(c, e, a, req, a.Evaluate(req))
			if (boundID != "" && live.ConversationApprovalID() != boundID) ||
				live.Outcome == toolperm.Deny || (live.Outcome == toolperm.Ask && !baseline.Answers(live)) {
				return operatorGrantRefused()
			}
		}
		return c.Err()
	}
}

func (r *Registry) withEffectApproval(ctx context.Context, e ExecutionContext, origin Origin) context.Context {
	r.mu.RLock()
	a := r.permission
	r.mu.RUnlock()
	exact, ok := a.(exactEffectAuthority)
	if !ok {
		return ctx
	}
	return WithExactApproval(ctx, func(actionCtx context.Context, effect toolperm.ExactEffect, recheck func(context.Context) error) error {
		if e.ParkForOperator == nil || origin.ConversationID == "" || e.OperationID == "" {
			return operatorGrantRefused()
		}
		resume, err := e.ParkForOperator(actionCtx, e.ToolCallID)
		if err != nil {
			return err
		}
		resumed := false
		defer func() {
			if !resumed {
				_ = resume(actionCtx)
			}
		}()
		return exact.ApproveExactly(actionCtx, askuser.Identity{ConversationID: seam.OpaqueID(origin.ConversationID), OperationID: e.OperationID, ToolCallID: e.ToolCallID}, effect, func(checkCtx context.Context) error {
			resumed = true
			if err := resume(checkCtx); err != nil {
				return err
			}
			if recheck != nil {
				if err := recheck(checkCtx); err != nil {
					return err
				}
			}
			return CheckExecutionOperatorGrant(checkCtx)
		})
	})
}
