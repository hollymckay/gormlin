package browser

// actions_input.go covers typing and delivery checks.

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

// Reads can overtake keys, so repeat only the observation and never the input.
func (f *Family) checkTypedValue(ctx context.Context, target Target, selector string, result *actionResult) error {
	first, finish := context.WithTimeout(ctx, 5*time.Second)
	read := f.readInputValue(first, target, selector, result)
	finish()
	if !read || *result.Readback != "" {
		return nil
	}
	retries, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	for retries.Err() == nil {
		select {
		case <-retries.Done():
		case <-time.After(50 * time.Millisecond):
			if retries.Err() != nil {
				break
			}
			if !f.readInputValue(retries, target, selector, result) || retries.Err() != nil {
				return unreadableAfterTyping()
			}
			if *result.Readback != "" {
				return nil
			}
		}
	}
	if ctx.Err() != nil {
		return unreadableAfterTyping()
	}
	return uncertainInput(newError(CodeInputDeliveryUnconfirmed, "type_into_selector",
		"the field is empty after typing; read the page before you type again", nil))
}

func unreadableAfterTyping() error {
	return uncertainInput(newError(CodeInputDeliveryUnconfirmed, "type_into_selector",
		"the field could not be read again after typing; read the page before you type again", nil))
}

func (f *Family) typeIntoSelector(ctx context.Context, params map[string]any) (tools.ToolResult, error) {
	start := time.Now()
	selector, err := requireString(params, "selector")
	if err != nil {
		return tools.ToolResult{}, newError(CodeUnknown, "type_into_selector", err.Error(), nil)
	}
	source, err := f.openTextSource(ctx, params)
	if err != nil {
		return tools.ToolResult{}, err
	}
	return f.typeSource(ctx, selector, optionalBool(params, "submit"), source, start)
}

func (f *Family) typeSource(ctx context.Context, selector string, submit bool, source textSource, start time.Time) (tools.ToolResult, error) {
	text, err := source.read()
	if err != nil {
		return tools.ToolResult{}, err
	}
	switch s := source.(type) {
	case fileText:
		return fillText(ctx, s.port, s.document, selector, text, s.name(), start)
	case literalText:
	default:
		return tools.ToolResult{}, sourceError("use text or text_file")
	}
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
	result.TextSource, result.TypedChars = source.name(), utf8.RuneCountInString(text)
	if text != "" {
		if err := f.checkTypedValue(ctx, target, selector, &result); err != nil {
			return tools.ToolResult{}, err
		}
	}
	if submit {
		if err := f.Host.Key(inputCtx, KeyEvent{IsEnter: true}); err != nil {
			return tools.ToolResult{}, hostInputError("type_into_selector", "host-injected type failed", err)
		}
	}
	if text == "" {
		f.readInputValue(ctx, target, selector, &result)
	}
	slog.InfoContext(ctx, "browser input "+outcome, "module", FamilyModule, "action", "type_into_selector",
		"dispatch_id", dispatchID, "input_path", "host-injected", "cursor_delta", *delta, "submit", submit,
		"input_delivery", delivery, "target_context_id", target.Context.ContextID,
		"target_observed_at", target.ObservedAt, "metadata_source", "target_measurement",
		"target_rect", target.Rect, "elapsed_ms", time.Since(start).Milliseconds(),
		"readback_status", result.ReadbackStatus, "read_error_code", result.ReadbackErrorCode,
		"readback_withheld_reason", result.ReadbackWithheldReason, "typed_chars", result.TypedChars, "text_source", result.TextSource)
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
