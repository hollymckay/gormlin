// ported from the earlier implementation's server_fakes_test.go
// ported 2026-09-21
// seam adaptation: the earlier fakeTool implemented its Tool interface
// (Name/Description/Schema/Execute); Gormlin's served set is a *tools.Registry of
// definitions plus handlers, so the fake is a definition-and-handler pair
// registered into a registry. Every other ported test in this package drives
// the face through these helpers, as they did through fakeTool.
// divergences: none.
package toolface

import (
	"context"
	"encoding/json"

	"github.com/jeffpierce/gormlin/internal/seam"
	"github.com/jeffpierce/gormlin/internal/tools"
)

// fakeFamily is one registrable family: its definition and its handler.
type fakeFamily struct {
	name        string
	description string
	schema      string
	run         func(ctx context.Context, call tools.ToolCall) (tools.ToolResult, error)
}

func (f fakeFamily) definition() tools.ToolDefinition {
	schema := f.schema
	if schema == "" {
		schema = `{"type":"object"}`
	}
	description := f.description
	if description == "" {
		description = "fake family for tests"
	}
	return tools.ToolDefinition{Name: f.name, Description: description, InputSchema: json.RawMessage(schema)}
}

func (f fakeFamily) handler() tools.RichHandler {
	if f.run != nil {
		return f.run
	}
	return func(context.Context, tools.ToolCall) (tools.ToolResult, error) {
		return tools.TextResult("ok"), nil
	}
}

// faceRegistry builds a registry holding exactly these families, the way
// MountFamilies builds one from a face's configured list.
func faceRegistry(families ...fakeFamily) *tools.Registry {
	registry := tools.NewRegistry()
	for _, family := range families {
		registry.RegisterRich(family.definition(), family.handler())
	}
	return registry
}

func fullPermissionTierReader() PermissionTierReader {
	return func(context.Context) (seam.ResolvedPermissionTier, error) {
		return seam.ResolvedPermissionTier{
			Tier: seam.PermissionTierFull, Source: seam.PermissionTierSourceAdminDefault,
			ConfigRevision: seam.ConfigRevisionInt(1),
		}, nil
	}
}

// notifyFamily is the echo family the earlier testServer registered.
var notifyFamily = fakeFamily{
	name: "notify",
	run: func(_ context.Context, call tools.ToolCall) (tools.ToolResult, error) {
		var args struct {
			Msg string `json:"msg"`
		}
		_ = json.Unmarshal(call.Arguments, &args)
		return tools.TextResult("echo:" + args.Msg), nil
	},
}

// testRole is the role every test face names; testRoleTools admits all of it.
const testRole = "agent:prime:main"

func testRoleTools(_ context.Context, role string, _ *tools.Registry) (*tools.AdmittedTools, error) {
	return tools.AdmitEverything(role), nil
}
