package main

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
	"testing"

	"github.com/jeffpierce/gormlin/internal/browser/cef"
	"github.com/jeffpierce/gormlin/internal/browser/dom"
	"github.com/jeffpierce/gormlin/internal/seam"
	browsertools "github.com/jeffpierce/gormlin/internal/tools/browser"
)

// Class 6: every fresh field read must withhold attempted origins even after refusal or lost acknowledgement.
func TestBrowserMCPFillOrigins(t *testing.T) {
	ctx := t.Context()
	pin := seam.BrowserReadContext{BrowserID: 7, FrameID: "frame", RendererID: "renderer", ContextID: "context"}
	var origin, script, code string
	s := &headlessSurface{session: &cef.AgentSession{FetchSession: &cef.FetchSession{}}, log: slog.New(slog.DiscardHandler)}
	s.eval = func(_ context.Context, _ *seam.BrowserReadContext, expression string) (string, seam.BrowserReadContext, error) {
		if expression == "location.origin" {
			return origin, pin, nil
		}
		script = expression
		return "", pin, context.Canceled
	}
	s.bundled = func(_ context.Context, expected *seam.BrowserReadContext, _ string) (string, seam.BrowserReadContext, error) {
		if expected == nil || *expected != pin {
			t.Fatal("missing document pin")
		}
		if code == "unconfirmed" {
			return "", pin, context.DeadlineExceeded
		}
		return `{"code":"` + code + `","length":1}`, pin, nil
	}
	d := headlessDOM{s}
	for i := 1; i <= 17; i++ {
		origin = fmt.Sprintf("https://field%d.invalid", i)
		code = "placed"
		if i == 1 {
			code = "disabled"
		} else if i == 2 {
			code = "unconfirmed"
		}
		document, err := d.Document(ctx)
		if err != nil || document.Origin != origin || d.Fill(ctx, document, "input", "x") != code {
			t.Fatal("fill outcome")
		}
		for _, read := range []struct {
			name string
			run  func()
		}{
			{"extract text", func() { d.ExtractPage(ctx, dom.ExtractRequest{Kind: dom.ExtractKindText}) }},
			{"extract elements", func() { d.ExtractPage(ctx, dom.ExtractRequest{Kind: dom.ExtractKindElements}) }},
			{"text", func() { d.Text(ctx) }}, {"elements", func() { d.Snapshot(ctx) }},
			{"target", func() { d.ReadTargetValue(ctx, browsertools.Target{Context: pin}, "input") }},
		} {
			script = ""
			read.run()
			if i <= 16 && (!strings.Contains(script, origin) || !strings.Contains(script, "https://field1.invalid") || strings.Contains(script, "filledOrigin=true")) || i == 17 && !strings.Contains(script, "filledOrigin=true") {
				t.Errorf("%s after %s at origin %d lacks withholding", read.name, code, i)
			}
		}
		if t.Failed() {
			return
		}
	}
}
