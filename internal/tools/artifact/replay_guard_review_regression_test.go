package artifact

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/jeffpierce/gormlin/internal/seam"
	"github.com/jeffpierce/gormlin/internal/tools"
	"github.com/jeffpierce/gormlin/internal/workspace"
)

func registeredCall(t *testing.T, root string, s *Store, admitted *tools.AdmittedTools, auth tools.PermissionAuthority, args any) tools.ToolResult {
	t.Helper()
	reg := tools.NewRegistry()
	reg.RegisterRich(Definition(), Handler(s))
	if auth != nil {
		reg.SetPermissions(auth, nil)
	}
	exec := tools.ExecutionContext{PermissionTier: seam.ResolvedPermissionTier{Tier: seam.PermissionTierProject},
		StandingAgentID: "agent", OperationID: "operation", WorkspaceRoot: root,
		ConversationTarget: seam.ConversationCoordinate{ConversationID: "conversation"}, Admitted: admitted}
	ctx := workspace.WithRoot(context.Background(), workspace.Root{Path: root})
	ctx = tools.WithExecutionContext(ctx, exec)
	encoded, _ := json.Marshal(args)
	result, err := reg.Run(ctx, tools.ToolCall{ID: "call", Name: "artifact", Arguments: encoded})
	if err != nil {
		t.Fatal(err)
	}
	return result
}
