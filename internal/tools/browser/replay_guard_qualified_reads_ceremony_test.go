package browser

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jeffpierce/gormlin/internal/browser/dom"
	"github.com/jeffpierce/gormlin/internal/seam"
	"github.com/jeffpierce/gormlin/internal/tools"
)

func TestReplayGuardDispatchTypedInputIgnoresMismatchedReadback(t *testing.T) {
	target := Target{Context: seam.BrowserReadContext{BrowserID: 7, FrameID: "frame", RendererID: "renderer", ContextID: "context"}, ObservedAt: "now"}
	host := measuredInputHost{observe: func(context.Context, string) {}}
	t.Run("file", func(t *testing.T) {
		const marker = "fixture-雪"
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, "input"), []byte(marker), 0600); err != nil {
			t.Fatal(err)
		}
		root, err := os.OpenRoot(dir)
		if err != nil {
			t.Fatal(err)
		}
		defer root.Close()
		var reads int
		var units int
		port := &recordingFillDOM{mismatchedReadbackDOM: mismatchedReadbackDOM{measuredInputDOM: measuredInputDOM{target: target}, reads: &reads, readback: TargetReadback{Context: target.Context, ObservedAt: "now", Value: marker}}}
		family := Family{TextFileRoot: root, DOM: port,
			Host: measuredInputHost{observe: func(_ context.Context, unit string) {
				units++
			}},
			AdmitMutation: func(ctx context.Context, _ string) (context.Context, error) { return ctx, nil }}
		var logs bytes.Buffer
		previous := slog.Default()
		slog.SetDefault(slog.New(slog.NewJSONHandler(&logs, nil)))
		defer slog.SetDefault(previous)
		result, err := family.Dispatch(t.Context(), tools.ToolCall{ID: "file", Arguments: []byte(`{"action":"type_into_selector","selector":"input","text_file":"input"}`)})
		if err != nil || port.documents != 1 || len(port.fills) != 1 || port.fills[0] != marker || units != 0 || len(result.Blocks) != 1 {
			t.Fatalf("expected one whole pinned fill; host units=%d fills=%d", units, len(port.fills))
		}
		raw := result.Blocks[0].Data
		if strings.Contains(string(raw), marker) || strings.Contains(result.Content, marker) || strings.Contains(logs.String(), marker) {
			t.Fatal("file marker escaped in reply or log")
		}
		var output actionResult
		if json.Unmarshal(raw, &output) != nil || output.ReadbackStatus != "withheld" || output.ReadbackWithheldReason != "secret_source" || output.Readback != nil || reads != 0 || output.TypedChars != 9 || output.TextSource != "text_file" || result.Failure != nil {
			t.Fatal("file input must withhold readback without reading the field")
		}
		if output.Outcome != "placed" || !strings.Contains(string(raw), `"input_path":"document-fill"`) || !strings.Contains(logs.String(), `"input_path":"document-fill"`) || !strings.Contains(logs.String(), `"typed_chars":9`) || !strings.Contains(logs.String(), `"text_source":"text_file"`) {
			t.Fatal("missing file input receipt")
		}
	})
	for _, tc := range []struct {
		name, cause string
		readback    TargetReadback
	}{
		{"context mismatch", "target_context_mismatch", TargetReadback{Context: seam.BrowserReadContext{BrowserID: 8, FrameID: "other-frame", RendererID: "other-renderer", ContextID: "other-context"}, Value: "other", ObservedAt: "now"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			family := &Family{DOM: mismatchedReadbackDOM{measuredInputDOM: measuredInputDOM{target: target}, readback: tc.readback}, Host: host,
				AdmitMutation: func(ctx context.Context, _ string) (context.Context, error) { return ctx, nil }}
			var logs bytes.Buffer
			previous := slog.Default()
			slog.SetDefault(slog.New(slog.NewJSONHandler(&logs, nil)))
			defer slog.SetDefault(previous)

			result, err := family.Dispatch(context.Background(), tools.ToolCall{ID: "call-1", Arguments: []byte(`{"action":"type_into_selector","selector":"input","text":"typed"}`)})
			if err != nil {
				t.Fatal(err)
			}
			var output actionResult
			if len(result.Blocks) != 1 || json.Unmarshal(result.Blocks[0].Data, &output) != nil {
				t.Fatalf("invalid type result: %+v", result)
			}
			if output.Outcome != "issued" || output.ReadbackStatus != "unavailable" || result.Failure != nil {
				t.Fatalf("typed action was reported as failed: result=%+v output=%+v", result, output)
			}
			if !strings.Contains(logs.String(), `"cause":"`+tc.cause+`"`) || !strings.Contains(logs.String(), `"receipt":true`) {
				t.Fatalf("readback mismatch cause missing from log: %s", logs.String())
			}
		})
	}
}

type mismatchedReadbackDOM struct {
	measuredInputDOM
	readback TargetReadback
	reads    *int
}

func (m mismatchedReadbackDOM) ReadPage(context.Context, string, *seam.BrowserReadContext) (dom.PageRead, error) {
	return dom.PageRead{}, nil
}

func (m mismatchedReadbackDOM) ReadTargetValue(context.Context, Target, string) (TargetReadback, error) {
	if m.reads != nil {
		*m.reads++
	}
	return m.readback, nil
}

type recordingFillDOM struct {
	mismatchedReadbackDOM
	documents int
	fills     []string
	code      string
}

func (d *recordingFillDOM) Document(context.Context) (FillDocument, error) {
	d.documents++
	return FillDocument{d.target.Context, "null"}, nil
}

func (d *recordingFillDOM) Fill(_ context.Context, pin FillDocument, selector, text string) string {
	d.fills = append(d.fills, text)
	if pin.Context != d.target.Context || pin.Origin != "null" || selector != "input" {
		return "unconfirmed"
	}
	if d.code != "" {
		return d.code
	}
	return "placed"
}
