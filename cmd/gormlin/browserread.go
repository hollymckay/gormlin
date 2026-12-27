package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"time"

	cef "github.com/jeffpierce/gormlin/internal/browser/cef"
	"github.com/jeffpierce/gormlin/internal/browser/dom"
	"github.com/jeffpierce/gormlin/internal/seam"
	"github.com/jeffpierce/gormlin/internal/tools"
	browsertools "github.com/jeffpierce/gormlin/internal/tools/browser"
)

// nativeRead carries only host-owned correlation/context through CEF IPC.
// Page console output is never a reply channel for production browser reads.
func (a *cefBrowserHost) nativeRead(ctx context.Context, expected *seam.BrowserReadContext, expression string) (string, seam.BrowserReadContext, error) {
	started := time.Now()
	provenance := tools.ExecutionContextFrom(ctx)
	handle := a.currentHandle(ctx)
	check, err := a.beginRead(ctx, "browser.read", handle)
	if err != nil {
		return "", seam.BrowserReadContext{}, err
	}
	result, err := a.host.ReadContextEval(ctx, handle, expected, expression)
	if check != nil {
		if accessErr := check(); accessErr != nil {
			return "", seam.BrowserReadContext{}, accessErr
		}
	}
	code, requestID := "observed", result.RequestID
	if err != nil {
		code = "read_failed"
		var nativeError *cef.ReadError
		if errors.As(err, &nativeError) {
			code, requestID = nativeError.Code, nativeError.RequestID
		}
	}
	slog.Log(ctx, nativeReadLogLevel(ctx, err), "browser native read settled", "module", "browser", "receipt", true,
		"operation_id", provenance.OperationID, "tool_call_id", provenance.ToolCallID,
		"config_revision", provenance.ConfigRevision, "request_id", requestID,
		"handle", handle,
		"expected_context", expected != nil, "outcome", code,
		"browser_id", result.Context.BrowserID, "frame_id", result.Context.FrameID,
		"renderer_id", result.Context.RendererID, "context_id", result.Context.ContextID,
		"result_bytes", len(result.Value), "elapsed_ms", time.Since(started).Milliseconds())
	if err != nil {
		return "", seam.BrowserReadContext{}, err
	}
	return result.Value, result.Context, nil
}

// Eval is retained for the existing BrowserHost port. Callers needing identity
// use the qualified DOM port below. This expression is measurement only.
func (a *cefBrowserHost) Eval(ctx context.Context, expression string) (string, error) {
	value, _, err := a.nativeRead(ctx, nil,
		`(function(){var value=(`+expression+`);return value==null?"":String(value);})()`)
	return value, err
}

type cefDOM struct {
	hostAdapter *cefBrowserHost
	// wiring receives the source-read observation. It is optional: a nil wiring
	// reads exactly the same page and only publishes no progress.
	wiring *browserWiring
}

func (d cefDOM) ReadPage(ctx context.Context, format string, expected *seam.BrowserReadContext) (dom.PageRead, error) {
	page, err := dom.NativeReadPage(ctx, d.hostAdapter.nativeRead, format, expected, dom.FilledOrigins{})
	if err == nil && d.wiring != nil && !d.wiring.tabPrivate(d.hostAdapter.currentHandle(ctx)) {
		d.wiring.observeSourceRead(ctx, page.URL)
	}
	return page, err
}

// Snapshot and Text satisfy the older measurement interface. Production
// read_page consumes ReadPage so these projections cannot discard provenance.
func (d cefDOM) Snapshot(ctx context.Context) ([]browsertools.SnapshotElement, error) {
	page, err := d.ReadPage(ctx, "elements", nil)
	if err != nil {
		return nil, err
	}
	return snapshotElements(page), nil
}

func snapshotElements(page dom.PageRead) []browsertools.SnapshotElement {
	out := make([]browsertools.SnapshotElement, len(page.Elements))
	for i, el := range page.Elements {
		out[i] = browsertools.SnapshotElement{
			Tag: el.Tag, Role: el.Role, Text: el.Text, Href: el.Href, Selector: el.Selector,
			X: float64(el.X), Y: float64(el.Y), Width: float64(el.Width), Height: float64(el.Height),
			Visible: el.Visible, Value: el.Value, ValueTruncated: el.ValueTruncated,
			ValueWithheld: el.ValueWithheld, Checked: el.Checked,
		}
	}
	return out
}

func (d cefDOM) Text(ctx context.Context) (string, error) {
	page, err := d.ReadPage(ctx, "text", nil)
	return page.Text, err
}

func (d cefDOM) ResolveTarget(ctx context.Context, selector string) (browsertools.Target, error) {
	return resolveTarget(ctx, d.hostAdapter.nativeRead, selector)
}

// resolveTarget measures selector through read, the surface's native evaluator.
func resolveTarget(ctx context.Context, read dom.NativeEvaluator, selector string) (browsertools.Target, error) {
	target, err := dom.NativeResolveTarget(ctx, read, selector)
	if err != nil {
		return browsertools.Target{}, err
	}
	return browsertools.Target{
		Rect: browsertools.Rect{X: float64(target.Rect.X), Y: float64(target.Rect.Y),
			Width: float64(target.Rect.Width), Height: float64(target.Rect.Height)},
		Hazard: target.Hazard, Reason: target.Reason,
		Context: target.Context, URL: target.URL, Title: target.Title, ObservedAt: target.ObservedAt,
	}, nil
}

// ReadTargetValue refuses to measure a successor V8 context. It verifies only
// this readback's context; CEF host-input delivery itself remains unfenced.
func (d cefDOM) ReadTargetValue(ctx context.Context, target browsertools.Target, selector string) (browsertools.TargetReadback, error) {
	return readTargetValue(ctx, d.hostAdapter.nativeRead, target, selector, dom.FilledOrigins{})
}

func readTargetValue(ctx context.Context, read dom.NativeEvaluator, target browsertools.Target, selector string, origins dom.FilledOrigins) (browsertools.TargetReadback, error) {
	if !target.Context.Valid() {
		return browsertools.TargetReadback{}, &cef.ReadError{Code: "invalid_request"}
	}
	value, executionContext, err := read(ctx, &target.Context, dom.NativeTargetValueExpression(selector, origins))
	if err != nil {
		return browsertools.TargetReadback{}, err
	}
	var result struct {
		HasValue      bool            `json:"has_value"`
		Value         json.RawMessage `json:"value"`
		ValueWithheld json.RawMessage `json:"value_withheld"`
		URL           string          `json:"url"`
		Title         string          `json:"title"`
		Truncated     bool            `json:"truncated"`
		Error         json.RawMessage `json:"error"`
	}
	if err := json.Unmarshal([]byte(value), &result); err != nil {
		return browsertools.TargetReadback{}, fmt.Errorf("browser target readback: invalid payload")
	}
	if len(result.Error) > 0 {
		return browsertools.TargetReadback{}, &cef.ReadError{Code: "unavailable"}
	}
	clipField := func(value string, limit int) string {
		runes := []rune(value)
		if len(runes) > limit {
			result.Truncated = true
			return string(runes[:limit])
		}
		return value
	}
	result.URL = clipField(result.URL, 4096)
	result.Title = clipField(result.Title, 512)
	observedAt := time.Now().UTC().Format(time.RFC3339Nano)
	var reason string
	if len(result.ValueWithheld) > 0 {
		var decoded string
		if json.Unmarshal(result.ValueWithheld, &decoded) == nil {
			reason = dom.NormalizeTargetValueWithheldReason(decoded)
		}
		if reason == "" {
			reason = "unreadable"
		}
	}
	if reason != "" {
		// Withholding wins over any contradictory value member in a malformed
		// renderer reply. The RawMessage is never decoded or serialized.
		result.Value = nil
		return browsertools.TargetReadback{Context: executionContext, URL: result.URL, Title: result.Title,
			ValueWithheld: reason, ObservedAt: observedAt}, nil
	}
	if len(result.Value) == 0 {
		return browsertools.TargetReadback{}, fmt.Errorf("browser target readback: missing value")
	}
	var observed *string
	if err := json.Unmarshal(result.Value, &observed); err != nil || observed == nil {
		return browsertools.TargetReadback{}, fmt.Errorf("browser target readback: invalid value")
	}
	observedValue := clipField(*observed, 20000)
	return browsertools.TargetReadback{Context: executionContext, URL: result.URL, Title: result.Title,
		HasValue: result.HasValue, Value: observedValue, ObservedAt: observedAt, Truncated: result.Truncated}, nil
}

// Evaluate and SelectOption are the agent page-script port (browser tool
// evaluate / select_option). They run in the active tab's main frame.
func (d cefDOM) Evaluate(ctx context.Context, expected *seam.BrowserReadContext, script string) (dom.Evaluation, error) {
	return dom.NativeEvaluate(ctx, d.hostAdapter.nativeRead, expected, script)
}

func (d cefDOM) SelectOption(ctx context.Context, expected *seam.BrowserReadContext, selector, optionText, optionValue, matchMode string) (dom.OptionSelection, error) {
	return dom.NativeSelectOption(ctx, d.hostAdapter.nativeRead, expected, selector, optionText, optionValue, matchMode)
}
