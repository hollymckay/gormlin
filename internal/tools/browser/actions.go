package browser

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"
	"unicode/utf8"

	"github.com/jeffpierce/gormlin/internal/seam"
	"github.com/jeffpierce/gormlin/internal/tools"
)

// actionResult reports the input outcome, the measured page, and any value
// read back from the field. Delivery confirmation comes from the native host.
type actionResult struct {
	Action                 string  `json:"action"`
	Outcome                string  `json:"outcome"`
	Readback               *string `json:"readback,omitempty"`
	ReadbackStatus         string  `json:"readback_status,omitempty"`
	ReadbackErrorCode      string  `json:"readback_error_code,omitempty"`
	ReadbackWithheldReason string  `json:"readback_withheld_reason,omitempty"`
	ReadbackTruncated      *bool   `json:"readback_truncated,omitempty"`
	URL                    string  `json:"url,omitempty"`
	Title                  string  `json:"title,omitempty"`
}

// resolveOrRefuse measures selector's target and enforces G1: a hazard found
// by DOM.ResolveTarget refuses the action with a typed ERR-BROWSER-TARGET; it
// never triggers a DOM-side dispatch as a fallback.
func (f *Family) resolveOrRefuse(ctx context.Context, action, selector string) (Target, error) {
	target, err := f.DOM.ResolveTarget(ctx, selector)
	if err != nil {
		return Target{}, newError(CodeTarget, action, fmt.Sprintf("selector %q could not be resolved", selector), err)
	}
	if !target.Context.Valid() {
		return Target{}, newError(CodeTarget, action, "the target's page frame is unknown", nil)
	}
	if stepLeftDocument(ctx, target.Context) {
		return Target{}, pageReplaced(action)
	}
	if !mayRead(ctx, target.URL) {
		target.URL, target.Title = "", ""
	}
	// JOIN RECONCILIATION: the landed measurement script classifies
	// ARIA combobox widgets as a hazard beyond the trust contract's
	// covered/off-viewport/disabled set. A combobox is exactly how every
	// modern search box presents (observed live: DuckDuckGo's own search
	// field), and refusing it makes the named capability impossible
	// by construction. It is a legitimate host-injected TEXT TARGET, so it
	// proceeds with an informational receipt; the native-select hazard
	// (genuinely un-typeable) and every G1 class still refuse.
	if target.Hazard == "combobox" {
		slog.InfoContext(ctx, "browser combobox target allowed", "module", FamilyModule,
			"action", action, "selector", selector, "reason", target.Reason)
		target.Hazard = ""
		target.Reason = ""
		return target, nil
	}
	if target.Hazard != "" {
		slog.InfoContext(ctx, "browser target refused", "module", FamilyModule, "receipt", true, "action", action,
			"selector", selector, "hazard", target.Hazard, "reason", target.Reason)
		return Target{}, newTargetError(action, target)
	}
	return target, nil
}

func (f *Family) navigate(ctx context.Context, params map[string]any) (tools.ToolResult, error) {
	url, err := requireString(params, "url")
	if err != nil {
		return tools.ToolResult{}, newError(CodeUnknown, "navigate", err.Error(), nil)
	}
	return f.navigation(ctx, "navigate", url)
}

func (f *Family) clickSelector(ctx context.Context, params map[string]any) (tools.ToolResult, error) {
	start := time.Now()
	selector, err := requireString(params, "selector")
	if err != nil {
		return tools.ToolResult{}, newError(CodeUnknown, "click_selector", err.Error(), nil)
	}
	target, refuseErr := f.resolveOrRefuse(ctx, "click_selector", selector)
	if refuseErr != nil {
		return tools.ToolResult{}, refuseErr
	}
	cx, cy := target.Rect.Center()
	inputCtx, dispatchID := withInputDispatch(seam.WithBrowserInputContext(ctx, target.Context), "click_selector", append(targetRectAttrs(target),
		slog.Int("selector_len", len(selector)))...)
	delta, measured, injectErr := measureCursorDelta(func() error {
		if err := f.Host.MouseMove(inputCtx, cx, cy); err != nil {
			return err
		}
		return f.Host.MouseClick(inputCtx, cx, cy)
	})
	if !measured {
		slog.DebugContext(ctx, "browser cursor measurement failed", "module", FamilyModule, "effect", "no visual cursor was drawn; the action itself proceeded", "action", "click_selector")
	}
	if injectErr != nil {
		return tools.ToolResult{}, hostInputError("click_selector", "host-injected click failed", injectErr)
	}
	outcome, delivery := inputOutcome(f.Host)
	slog.InfoContext(ctx, "browser input "+outcome, "module", FamilyModule, "action", "click_selector",
		"dispatch_id", dispatchID, "input_path", "host-injected", "cursor_delta", *delta,
		"input_delivery", delivery, "target_context_id", target.Context.ContextID,
		"target_observed_at", target.ObservedAt, "metadata_source", "target_measurement",
		"target_rect", target.Rect, "elapsed_ms", time.Since(start).Milliseconds())
	result, err := tools.JSONResult(actionResult{
		Action: "click_selector", Outcome: outcome, URL: target.URL, Title: target.Title,
	})
	if err != nil {
		return tools.ToolResult{}, err
	}
	return frameToolResult(ctx, NewWebContentSecurity("browser.click_selector"), result)
}

func inputOutcome(host BrowserHost) (outcome, delivery string) {
	if confirming, ok := host.(interface{ ConfirmsInputDelivery() bool }); ok && confirming.ConfirmsInputDelivery() {
		return "delivered", "renderer_confirmed"
	}
	return "issued", "not_context_fenced"
}

func hostInputError(action, message string, err error) *Error {
	var unconfirmed interface{ InputDeliveryUnconfirmed() bool }
	if errors.As(err, &unconfirmed) && unconfirmed.InputDeliveryUnconfirmed() {
		detail := "The input may have reached the page."
		var caused interface{ InputRefusalCause() string }
		if errors.As(err, &caused) {
			detail += " The host reported " + caused.InputRefusalCause() + "."
		}
		return uncertainInput(newError(CodeInputDeliveryUnconfirmed, action, detail+" Check the page before acting again.", err))
	}
	var named interface{ RefusalCode() string }
	if errors.As(err, &named) {
		if code := named.RefusalCode(); code != "" {
			var caused interface{ InputRefusalCause() string }
			if errors.As(err, &caused) {
				code += ", cause " + caused.InputRefusalCause()
			}
			if action == "type_into_selector" {
				return uncertainInput(newError(CodeInputRefused, action, "Native input unit refused ("+code+"). Earlier input in this action may have reached the page.", err))
			}
			return newError(CodeInputRefused, action, "Native input unit refused ("+code+").", err)
		}
		return uncertainInput(newError(CodeUnknown, action, message+": some input in the unit may have reached the page", err))
	}
	return newError(CodeUnknown, action, message, err)
}

func (f *Family) typeIntoSelector(ctx context.Context, params map[string]any) (tools.ToolResult, error) {
	start := time.Now()
	selector, err := requireString(params, "selector")
	if err != nil {
		return tools.ToolResult{}, newError(CodeUnknown, "type_into_selector", err.Error(), nil)
	}
	text, err := requireString(params, "text")
	if err != nil {
		return tools.ToolResult{}, newError(CodeUnknown, "type_into_selector", err.Error(), nil)
	}
	submit := optionalBool(params, "submit")

	target, refuseErr := f.resolveOrRefuse(ctx, "type_into_selector", selector)
	if refuseErr != nil {
		return tools.ToolResult{}, refuseErr
	}
	cx, cy := target.Rect.Center()
	// The host correlates every native unit to the measured renderer context.
	inputCtx, dispatchID := withInputDispatch(seam.WithBrowserInputContext(ctx, target.Context), "type_into_selector", append(targetRectAttrs(target),
		slog.Int("selector_len", len(selector)), slog.Bool("submit", submit))...)

	sent := 0
	delta, measured, injectErr := measureCursorDelta(func() error {
		// Click to focus, then key events per rune; Enter last when submit.
		if err := f.Host.MouseMove(inputCtx, cx, cy); err != nil {
			return err
		}
		if err := f.Host.MouseClick(inputCtx, cx, cy); err != nil {
			return err
		}
		for _, r := range text {
			if err := f.Host.Key(inputCtx, KeyEvent{Character: r}); err != nil {
				return fmt.Errorf("key event failed: %w", err)
			}
			sent++
		}
		if submit {
			return f.Host.Key(inputCtx, KeyEvent{IsEnter: true})
		}
		return nil
	})
	if !measured {
		slog.DebugContext(ctx, "browser cursor measurement failed", "module", FamilyModule, "effect", "no visual cursor was drawn; the action itself proceeded", "action", "type_into_selector")
	}
	if injectErr != nil {
		if changed := pageChangedWhileTyping(injectErr, sent, text); changed != nil {
			return tools.ToolResult{}, changed
		}
		return tools.ToolResult{}, hostInputError("type_into_selector", "host-injected type failed", injectErr)
	}

	// Keys are sent, not confirmed one by one: the field is read back below.
	outcome, delivery := "issued", "field_read_back"
	result := actionResult{Action: "type_into_selector", Outcome: outcome, URL: target.URL, Title: target.Title}
	f.readInputValue(ctx, target, selector, &result)
	slog.InfoContext(ctx, "browser input "+outcome, "module", FamilyModule, "action", "type_into_selector",
		"dispatch_id", dispatchID, "input_path", "host-injected", "cursor_delta", *delta, "submit", submit,
		"input_delivery", delivery, "target_context_id", target.Context.ContextID,
		"target_observed_at", target.ObservedAt, "metadata_source", "target_measurement",
		"target_rect", target.Rect, "elapsed_ms", time.Since(start).Milliseconds(),
		"readback_status", result.ReadbackStatus, "read_error_code", result.ReadbackErrorCode,
		"readback_withheld_reason", result.ReadbackWithheldReason, "typed_chars", utf8.RuneCountInString(text))
	encoded, err := tools.JSONResult(result)
	if err != nil {
		return tools.ToolResult{}, err
	}
	framed, err := frameToolResult(ctx, NewWebContentSecurity("browser.type_into_selector"), encoded)
	if err == nil {
		framed.Failure = readbackFailure(result)
	}
	return framed, err
}

func (f *Family) screenshot(ctx context.Context, operationID, toolCallID string, privateAccessCheck func() error) (tools.ToolResult, error) {
	start := time.Now()
	// The browser process names the document before and after the capture; the
	// picture is kept only when the agent may see every local file it could show.
	before, tied, err := f.drawnDocument(ctx, "screenshot")
	if err != nil {
		return tools.ToolResult{}, err
	}
	captured, err := f.Host.Capture(ctx)
	if err != nil {
		slog.WarnContext(ctx, "browser capture failed", "module", FamilyModule, "receipt", true,
			"effect", "no screenshot was returned to the agent",
			"operation_id", operationID, "tool_call_id", toolCallID, "cause", err)
		return tools.ToolResult{}, newError(CodeCapture, "screenshot", "browser capture failed: "+err.Error(), err)
	}
	if tied {
		if err := f.confirmCapturedDocument(ctx, "screenshot", before); err != nil {
			return tools.ToolResult{}, err
		}
	}
	if f.Objects == nil {
		return tools.ToolResult{}, newError(CodeCapture, "screenshot", "object store is unavailable", nil)
	}
	jpegBytes, sent, err := screenshotJPEG(captured.PNG)
	if err != nil {
		return tools.ToolResult{}, newError(CodeCapture, "screenshot", "screenshot JPEG encoding failed", err)
	}
	if privateAccessCheck != nil {
		if err := privateAccessCheck(); err != nil {
			return tools.ToolResult{}, err
		}
	}
	ref, err := f.Objects.Put(ctx, jpegBytes, "image/jpeg")
	if err != nil {
		return tools.ToolResult{}, newError(CodeCapture, "screenshot", "immutable object publication failed", err)
	}
	uri := f.Objects.URI(ref)
	image := tools.ImageResult(jpegBytes, "image/jpeg")
	image.Blocks[0].URI = uri
	image.Blocks[0].Filename = toolCallID + ".jpg"
	// Canonical consumers resolve the verified object; no inline image bytes
	// enter stream frames, logs, or transcript storage.
	image.Blocks[0].Data = nil
	execution := tools.ExecutionContextFrom(ctx)

	// Origin, object digest, capture path and timing are in the log line below.
	fields := map[string]any{"action": "screenshot", "uri": uri, "width": sent.X, "height": sent.Y}
	if sent.X != captured.Width || sent.Y != captured.Height {
		fields["captured_width"], fields["captured_height"] = captured.Width, captured.Height
	}
	meta, jsonErr := tools.JSONResult(fields)
	if jsonErr != nil {
		return tools.ToolResult{}, jsonErr
	}

	audit := []any{"module", FamilyModule, "action", "screenshot",
		"receipt", true, "operation_id", operationID, "tool_call_id", toolCallID,
		"capture_path", captured.Metadata.Source, "capture", captured.Metadata,
		"width", sent.X, "height", sent.Y, "captured_width", captured.Width, "captured_height", captured.Height,
		"accepted_origin", execution.AcceptedOrigin, "standing_agent_id", execution.StandingAgentID,
		"config_revision", execution.ConfigRevision, "elapsed_ms", time.Since(start).Milliseconds()}
	if tied {
		audit = append(audit, "document_source", "chromium_committed_main_frame", "document_id", before.Document)
	}
	if privateAccessCheck == nil {
		audit = append(audit, "uri", uri, "object", ref)
	}
	slog.InfoContext(ctx, "browser action completed", audit...)
	result := meta
	result.Blocks = append(image.Blocks, meta.Blocks...)
	return frameToolResult(ctx, NewWebContentSecurity("browser.screenshot"), result)
}
