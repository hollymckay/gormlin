package exec

import (
	"context"

	"github.com/jeffpierce/gormlin/internal/tools"
)

// operatorGrantBeforeLaunch carries the call's own permission check onto the
// job's launch, which can come after the tool context is cancelled.
func operatorGrantBeforeLaunch(ctx context.Context) func(context.Context) error {
	return tools.ExecutionContextFrom(ctx).RecheckActionPermission
}
