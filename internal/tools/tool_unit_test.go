package tools_test

import (
	"context"

	"github.com/jeffpierce/gormlin/internal/seam"
	"github.com/jeffpierce/gormlin/internal/tools"
)

func fullTierContext(ctx context.Context) context.Context {
	return tools.WithExecutionContext(ctx, tools.ExecutionContext{PermissionTier: seam.ResolvedPermissionTier{
		Tier: seam.PermissionTierFull, Source: seam.PermissionTierSourceAdminDefault}})
}
