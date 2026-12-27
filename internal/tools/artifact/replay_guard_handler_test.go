package artifact

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/jeffpierce/gormlin/internal/objects"
	"github.com/jeffpierce/gormlin/internal/seam"
	"github.com/jeffpierce/gormlin/internal/tools"
	"github.com/jeffpierce/gormlin/internal/workspace"
)

func TestReplayGuardCreatePathListPagingAndBinaryIncludeRefusal(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "picture.png")
	if err := os.WriteFile(path, []byte("\x89PNG\r\n\x1a\n"), 0600); err != nil {
		t.Fatal(err)
	}
	s := testStore(t)
	ctx := testContext(root)
	created := registeredCall(t, root, s, nil, nil, map[string]any{"action": "create", "title": "Picture", "path": path})
	var receipt Receipt
	if err := json.Unmarshal([]byte(created.Content), &receipt); err != nil {
		t.Fatal(err)
	}
	if receipt.Family != "image" || receipt.Filename != "picture.png" {
		t.Fatalf("receipt=%+v", receipt)
	}
	bad := call(t, s, ctx, map[string]any{"action": "get", "id": receipt.ID, "include_content": true})
	if !bad.IsError || !strings.Contains(bad.Content, "ERR-ARTIFACT-BINARY-CONTENT") {
		t.Fatalf("expected typed refusal: %+v", bad)
	}
	call(t, s, ctx, map[string]any{"action": "create", "title": "Second", "content": "# two"})
	page := call(t, s, ctx, map[string]any{"action": "list", "offset": 0, "limit": 1})
	var got struct {
		Artifacts []Receipt `json:"artifacts"`
		Total     int       `json:"total"`
		Next      int       `json:"next_offset"`
	}
	if err := json.Unmarshal([]byte(page.Content), &got); err != nil {
		t.Fatal(err)
	}
	if len(got.Artifacts) != 1 || got.Total != 2 || got.Next != 1 || got.Artifacts[0].Title != "Second" {
		t.Fatalf("page=%+v", got)
	}
	second := call(t, s, ctx, map[string]any{"action": "list", "offset": got.Next, "limit": 1})
	var page2 struct {
		Artifacts []Receipt `json:"artifacts"`
		Total     int       `json:"total"`
	}
	if err := json.Unmarshal([]byte(second.Content), &page2); err != nil || len(page2.Artifacts) != 1 || page2.Total != 2 || page2.Artifacts[0].Title != "Picture" {
		t.Fatalf("second page=%+v err=%v", page2, err)
	}

	const damaged = "00000000000000000000000000000000.json"
	if err := os.WriteFile(filepath.Join(s.Root, damaged), []byte("{"), 0600); err != nil {
		t.Fatal(err)
	}
	var logs bytes.Buffer
	previous := slog.Default()
	t.Cleanup(func() { slog.SetDefault(previous) })
	slog.SetDefault(slog.New(slog.NewJSONHandler(&logs, &slog.HandlerOptions{Level: slog.LevelWarn})))
	list := call(t, s, ctx, map[string]any{"action": "list"})
	var full struct {
		Artifacts []Receipt
		Total     int
	}
	if list.IsError || json.Unmarshal([]byte(list.Content), &full) != nil || full.Total != 2 || len(full.Artifacts) != 2 ||
		full.Artifacts[0].ID != got.Artifacts[0].ID || full.Artifacts[1].ID != page2.Artifacts[0].ID {
		t.Fatalf("expected both artifacts in page order despite damaged manifest: %s", list.Content)
	}
	var warning struct {
		Level, Msg, Module, First string
		Skipped                   int
	}
	if err := json.Unmarshal(logs.Bytes(), &warning); err != nil || warning.Level != "WARN" ||
		warning.Msg != "artifact manifest skipped" || warning.Module != "artifact" ||
		warning.Skipped != 1 || !strings.HasPrefix(warning.First, damaged+": ") {
		t.Fatalf("expected one manifest warning, got %s", logs.String())
	}
}

func TestReplayGuardReceiptIsSmallAndContainsNoContent(t *testing.T) {
	s := testStore(t)
	ctx := testContext("")
	// A receipt requires the renamed manifest and its root entry to be durable.
	original := manifestDirSync
	t.Cleanup(func() { manifestDirSync = original })
	var dirs []string
	var published string
	manifestDirSync = func(dir string) error {
		if len(dirs) == 0 {
			entries, err := os.ReadDir(s.Root)
			if err != nil || len(entries) != 1 {
				t.Fatalf("expected one published manifest: %v", err)
			}
			published = entries[0].Name()
		}
		dirs = append(dirs, dir)
		return nil
	}
	body := map[string]any{"action": "create", "title": "Hello", "content": "<h1>secret body</h1>"}
	result := call(t, s, ctx, body)
	if result.IsError {
		t.Fatal(result.Content)
	}
	var rec Receipt
	if err := json.Unmarshal([]byte(result.Content), &rec); err != nil {
		t.Fatal(err)
	}
	if len(result.Content) >= 2048 || strings.Contains(result.Content, "secret body") || rec.Schema != "gormlin.artifact.receipt.v1" || rec.Version != 1 {
		t.Fatalf("unexpected receipt: %s", result.Content)
	}
	if len(rec.ID) != 32 || len(rec.Digest) != 64 || rec.URI == "" || rec.Family != "html" {
		t.Fatalf("incomplete receipt: %+v", rec)
	}
	if published != rec.ID+".json" || !slices.Equal(dirs, []string{s.Root, filepath.Dir(s.Root)}) {
		t.Errorf("manifest at sync=%q, directories=%v", published, dirs)
	}
	manifestDirSync = func(string) error { return os.ErrInvalid }
	failed := call(t, s, ctx, body)
	if !failed.IsError || !strings.Contains(failed.Content, "ERR-ARTIFACT-STORE") || strings.Contains(failed.Content, rec.Schema) {
		t.Error("manifest sync failure did not refuse the receipt with ERR-ARTIFACT-STORE")
	}
	got := call(t, s, ctx, map[string]any{"action": "get", "id": rec.ID, "include_content": true})
	var withContent struct {
		Content string  `json:"content"`
		Receipt Receipt `json:"receipt"`
	}
	if err := json.Unmarshal([]byte(got.Content), &withContent); err != nil || withContent.Content != "<h1>secret body</h1>" {
		t.Fatalf("include_content failed: %+v %v", withContent, err)
	}
}

func call(t *testing.T, s *Store, ctx context.Context, body any) tools.ToolResult {
	t.Helper()
	args, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	result, err := Handler(s)(ctx, tools.ToolCall{ID: "call", Arguments: args})
	if err != nil {
		return tools.ToolResult{Content: err.Error(), IsError: true}
	}
	return result
}

func testContext(root string) context.Context {
	ctx := tools.WithExecutionContext(context.Background(), tools.ExecutionContext{PermissionTier: seam.ResolvedPermissionTier{Tier: seam.PermissionTierFull}, StandingAgentID: "agent", OperationID: "operation", ConversationTarget: seam.ConversationCoordinate{ConversationID: "conversation"}})
	if root != "" {
		ctx = workspace.WithRoot(ctx, workspace.Root{Path: root})
	}
	return ctx
}

func testStore(t *testing.T) *Store {
	t.Helper()
	root := t.TempDir()
	return &Store{Root: filepath.Join(root, "records"), Objects: objects.Store{Root: filepath.Join(root, "objects")}}
}
