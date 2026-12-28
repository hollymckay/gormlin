package main

import (
	"context"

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

func operatorGrantRecheckFailure(cause string) error {
	return seam.TypedError{Code: "ERR-OPERATOR-GRANT-REVOKED", Phase: seam.PhaseValidation,
		Message:      "The operator’s permissions for this work changed or could not be checked. Start the work again with current permissions.",
		Presentation: seam.PresentationUserAction, UnderlyingCause: seam.UnderlyingCause{Source: "operator_grant", Type: cause}}
}
