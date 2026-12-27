package browser

import (
	"context"
	"log/slog"
	"time"
	"unicode/utf8"

	"github.com/jeffpierce/gormlin/internal/browser/dom"
	"github.com/jeffpierce/gormlin/internal/seam"
	"github.com/jeffpierce/gormlin/internal/tools"
)

type FillDocument struct {
	Context seam.BrowserReadContext
	Origin  string
}

// FillDOM binds the destination before opening a file so navigation cannot redirect its contents.
type FillDOM interface {
	Document(context.Context) (FillDocument, error)
	Fill(context.Context, FillDocument, string, string) string
}

var fillRefusals = map[string]string{
	"stale_context":  "Read the page again before filling the field.",
	"bad_selector":   "Use a valid CSS selector of at most 1024 bytes.",
	"not_found":      "Choose an existing field in the main document.",
	"not_text_field": "Choose a text input or textarea.",
	"disabled":       "Choose an enabled field.",
	"read_only":      "Choose a writable field.",
	"value_rejected": "Use text accepted by the field; the previous value was restored.",
	"too_large":      "Use a shorter value of at most 131072 bytes.",
}

func fillError(message string) error {
	return newError("ERR-BROWSER-FILL", "type_into_selector", message, nil)
}

func fillText(ctx context.Context, port FillDOM, document FillDocument, selector, text, source string, start time.Time) (tools.ToolResult, error) {
	text = dom.NormalizeFillText(text)
	code := port.Fill(ctx, document, selector, text)
	if message, ok := fillRefusals[code]; ok {
		return tools.ToolResult{}, fillError(message)
	}
	if code != "placed" && code != "changed_by_page" {
		return tools.ToolResult{}, uncertainInput(newError(CodeInputDeliveryUnconfirmed, "type_into_selector", "The input may have reached the page. Check the page before acting again.", nil))
	}
	result := actionResult{Action: "type_into_selector", Outcome: code, InputPath: "document-fill",
		TextSource: source, TypedChars: utf8.RuneCountInString(text),
		ReadbackStatus: "withheld", ReadbackWithheldReason: "secret_source"}
	slog.InfoContext(ctx, "browser input "+code, "module", FamilyModule, "receipt", true, "action", result.Action,
		"input_path", result.InputPath, "typed_chars", result.TypedChars, "text_source", source,
		"target_context_id", document.Context.ContextID, "elapsed_ms", time.Since(start).Milliseconds())
	encoded, err := tools.JSONResult(result)
	if err != nil {
		return tools.ToolResult{}, err
	}
	return frameToolResult(ctx, NewWebContentSecurity("browser.type_into_selector"), encoded)
}
