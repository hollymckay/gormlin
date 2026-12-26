package toolface

import (
	"context"
	"errors"
	"fmt"

	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/jeffpierce/gormlin/internal/seam"
	"github.com/jeffpierce/gormlin/internal/tools"
)

func toolNames(list *mcp.ListToolsResult) []string {
	names := make([]string, 0, len(list.Tools))
	for _, tool := range list.Tools {
		names = append(names, tool.Name)
	}
	return names
}

func firstText(t *testing.T, result *mcp.CallToolResult) string {
	t.Helper()
	if len(result.Content) == 0 {
		t.Fatalf("result has no content: %+v", result)
	}
	text, ok := result.Content[0].(*mcp.TextContent)
	if !ok {
		t.Fatalf("first block is %T, want text", result.Content[0])
	}
	return text.Text
}

func exchangeFor(t *testing.T, rec *recorder, mcpMethod string) exchange {
	t.Helper()
	for _, seen := range rec.exchanges() {
		if seen.mcpMethod == mcpMethod {
			return seen
		}
	}
	t.Fatalf("no %s exchange recorded", mcpMethod)
	return exchange{}
}

// (b) A client pinned to 2025-06-18: initialize returns 2025-06-18 with
// listChanged false, list and call work as before, a refusal is a result
// carrying the owner's code and the face name, and no response carries
// Mcp-Session-Id.
func TestSDKClient_Legacy20250618(t *testing.T) {
	ctx := context.Background()
	var roleDown atomic.Bool
	failing := fakeFamily{name: "config_reload", run: func(context.Context, tools.ToolCall) (tools.ToolResult, error) {
		return tools.ToolResult{}, errors.New("ERR-CONFIG-STALE: the owner refused this reload")
	}}
	logs := &syncBuffer{}
	face := seam.FaceConfig{ID: "legacy-face", Label: "legacy-face", Families: []string{"notify", "config_reload"}}
	s := New(Options{Name: "gormlin-palace", Version: "test", Label: face.Identity(), FaceID: face.ID,
		Registry: faceRegistry(notifyFamily, failing), Policy: NewPolicy(face, face.Families),
		ReadPermissionTier: fullPermissionTierReader(), Role: testRole, Families: face.Families, Log: logs.logger(),
		RoleTools: func(ctx context.Context, role string, registry *tools.Registry) (*tools.AdmittedTools, error) {
			if roleDown.Load() {
				return nil, errors.New("agents database unavailable")
			}
			return testRoleTools(ctx, role, registry)
		}})
	listening := startFace(t, s)
	rec := newRecorder()
	session := connect(t, listening.Address, "2025-06-18", nil, rec)

	init := session.InitializeResult()
	if init.ProtocolVersion != "2025-06-18" || init.Capabilities.Tools == nil || init.Capabilities.Tools.ListChanged {
		t.Fatalf("initialize = %q tools=%+v, want 2025-06-18 with listChanged false", init.ProtocolVersion, init.Capabilities.Tools)
	}
	initialize := exchangeFor(t, rec, "")
	if !strings.Contains(string(initialize.body), `"capabilities":{"tools":{}}`) || strings.Contains(string(initialize.body), "resultType") {
		t.Fatalf("raw initialize: %s", initialize.body)
	}
	list, err := session.ListTools(ctx, nil)
	if err != nil || !slices.Equal(toolNames(list), []string{"config_reload", "notify"}) {
		t.Fatalf("list: %v %v", toolNames(list), err)
	}
	echo, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "notify", Arguments: map[string]any{"msg": "hi"}})
	if err != nil || echo.IsError || firstText(t, echo) != "echo:hi" {
		t.Fatalf("call: %v %+v", err, echo)
	}
	owner, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "config_reload", Arguments: map[string]any{}})
	if err != nil || !owner.IsError || firstText(t, owner) != "ERR-CONFIG-STALE: the owner refused this reload" {
		t.Fatalf("owner failure: %v %+v", err, owner)
	}
	roleDown.Store(true)
	refused, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "notify", Arguments: map[string]any{"msg": "hi"}})
	if err != nil || !refused.IsError || !strings.HasPrefix(firstText(t, refused), tools.CodeToolRoleDenied+`: tool face "legacy-face"`) {
		t.Fatalf("refusal: %v %+v", err, refused)
	}
	_, err = session.CallTool(ctx, &mcp.CallToolParams{Name: "nope", Arguments: map[string]any{}})
	if err == nil || !strings.Contains(err.Error(), `unknown tool "nope" on tool face "legacy-face"`) {
		t.Fatalf("unknown tool: %v", err)
	}
	for _, seen := range rec.exchanges() {
		if seen.header.Get("Mcp-Session-Id") != "" {
			t.Fatalf("%s answered with Mcp-Session-Id", seen.method)
		}
		if seen.method == "POST" && seen.status == 200 && !strings.HasPrefix(seen.header.Get("Content-Type"), "application/json") {
			t.Fatalf("POST answered %q", seen.header.Get("Content-Type"))
		}
	}
	logs.waitRecord(t, "tool face client seen", map[string]any{"client": "face-probe", "protocol": "2025-06-18",
		"era": "legacy", "method": "initialize"})
	logs.waitRecord(t, "tool face answered a non-POST request 405", map[string]any{"method": "GET"})
	t.Logf("legacy exchanges: %s", describeExchanges(rec))
}

func describeExchanges(rec *recorder) string {
	var lines []string
	for _, seen := range rec.exchanges() {
		lines = append(lines, fmt.Sprintf("%s %d %s session=%q", seen.method, seen.status, seen.header.Get("Content-Type"), seen.header.Get("Mcp-Session-Id")))
	}
	return strings.Join(lines, "; ")
}
