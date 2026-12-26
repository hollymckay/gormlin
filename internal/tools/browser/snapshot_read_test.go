package browser

import (
	"context"
	"encoding/json"
	"errors"

	"testing"

	"github.com/jeffpierce/gormlin/internal/browser/dom"

	"github.com/jeffpierce/gormlin/internal/seam"
	"github.com/jeffpierce/gormlin/internal/tools"
)

// fixedSnapshotDOM serves one fixed page and tree, or a fixed AX error.
type fixedSnapshotDOM struct {
	text  string
	axErr error
}

func (d fixedSnapshotDOM) SnapshotOwner(context.Context) (string, error) { return "tab:7", nil }
func (d fixedSnapshotDOM) ExtractPage(_ context.Context, req dom.ExtractRequest) (string, dom.Extraction, error) {
	return "tab:7", dom.Extraction{Kind: req.Kind, Text: d.text, URL: "https://example.test/",
		Context: seam.BrowserReadContext{BrowserID: 1, FrameID: "f", RendererID: "r", ContextID: "c"}}, nil
}
func (d fixedSnapshotDOM) ExtractAccessibility(context.Context) (string, dom.AccessibilityExtraction, error) {
	return "", dom.AccessibilityExtraction{}, d.axErr
}
func (fixedSnapshotDOM) Snapshot(context.Context) ([]SnapshotElement, error) { return nil, nil }
func (fixedSnapshotDOM) Text(context.Context) (string, error)                { return "", nil }
func (fixedSnapshotDOM) ResolveTarget(context.Context, string) (Target, error) {
	return Target{}, errors.New("unused")
}

func readPageCall(t *testing.T, f *Family, args map[string]any) (map[string]any, error) {
	t.Helper()
	raw, _ := json.Marshal(args)
	result, err := f.Dispatch(context.Background(), tools.ToolCall{ID: "c", Arguments: raw})
	if err != nil {
		return nil, err
	}
	var payload map[string]any
	if err := json.Unmarshal(result.Blocks[0].Data, &payload); err != nil {
		t.Fatal(err)
	}
	return payload, nil
}
