package dom

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/jeffpierce/gormlin/internal/seam"
)

// NativeEvaluator is the process-message-backed evaluator. It returns the
// string result and the native context which actually executed it.
type NativeEvaluator func(context.Context, *seam.BrowserReadContext, string) (string, seam.BrowserReadContext, error)

type ReadLimits struct {
	MaxNodes                 int  `json:"max_nodes"`
	MaxElements              int  `json:"max_elements"`
	MaxTextChars             int  `json:"max_text_chars"`
	VisitedNodes             int  `json:"visited_nodes"`
	ReturnedElements         int  `json:"returned_elements"`
	RootCandidateScanLimited bool `json:"root_candidate_scan_limited"`
}

type PageRead struct {
	Context            seam.BrowserReadContext `json:"execution_context"`
	URL                string                  `json:"url"`
	Title              string                  `json:"title"`
	DocumentReadyState string                  `json:"document_ready_state"`
	Text               string                  `json:"text"`
	TextOffset         int                     `json:"text_offset"`
	NextOffset         *int                    `json:"next_offset,omitempty"`
	TotalChars         *int                    `json:"total_chars,omitempty"`
	Viewport           *ViewportGeometry       `json:"viewport,omitempty"`
	Elements           []SnapshotElement       `json:"elements,omitempty"`
	Truncated          bool                    `json:"truncated"`
	TruncationReasons  []string                `json:"truncation_reasons,omitempty"`
	ObservedAt         string                  `json:"observed_at"`
	Limits             ReadLimits              `json:"limits"`
	FormValues         FieldValues             `json:"form_values"`
}

// QualifiedTarget keeps target geometry, page metadata, and native context outside page JSON.
type QualifiedTarget struct {
	Target
	Context    seam.BrowserReadContext `json:"execution_context"`
	URL        string                  `json:"url"`
	Title      string                  `json:"title"`
	ObservedAt string                  `json:"observed_at"`
}

// NativeReadError deliberately omits the evaluator result and expression from
// Error. The wrapped cause remains available to typed callers and errors.Is.
type NativeReadError struct {
	Code  string
	cause error
}

func (e *NativeReadError) Error() string         { return "native DOM read failed: " + e.Code }
func (e *NativeReadError) Unwrap() error         { return e.cause }
func (e *NativeReadError) ReadErrorCode() string { return e.Code }

const (
	nativeMaxNodes = 5000
	// nativeMaxPagedNodes is the walk ceiling for format=text, which pages.
	nativeMaxPagedNodes = 50000
	nativeMaxElements   = 256
	nativeMaxTextChars  = 20000
	nativeMaxURL        = 4096
	nativeMaxTitle      = 512
	nativeMaxSelector   = 1024
)

func NativeReadPage(ctx context.Context, eval NativeEvaluator, format string, expected *seam.BrowserReadContext, origins FilledOrigins) (PageRead, error) {
	if err := validNativeCall(ctx, eval); err != nil {
		return PageRead{}, err
	}
	if expected != nil && !expected.Valid() {
		return PageRead{}, &NativeReadError{Code: "invalid_request", cause: errors.New("invalid expected native execution context")}
	}
	if format != "text" && format != "elements" {
		return PageRead{}, &NativeReadError{Code: "invalid_request", cause: errors.New("unsupported page format")}
	}
	offset := textOffsetFrom(ctx)
	if err := validTextOffset(format, offset); err != nil {
		return PageRead{}, err
	}
	raw, nativeContext, err := eval(ctx, expected, nativePageExpression(format, offset, origins))
	if err != nil {
		return PageRead{}, wrapNativeError(err)
	}
	if !nativeContext.Valid() {
		return PageRead{}, &NativeReadError{Code: "result_type", cause: errors.New("invalid native execution context")}
	}
	if expected != nil && nativeContext != *expected {
		return PageRead{}, &NativeReadError{Code: "stale_context", cause: errors.New("native evaluator returned an unexpected context")}
	}
	page, err := decodeNativePage(raw)
	if err != nil {
		return PageRead{}, err
	}
	page.Context = nativeContext
	page.ObservedAt = time.Now().UTC().Format(time.RFC3339Nano)
	page.Limits = normalizeLimits(page.Limits)
	page.FormValues = normalizeFieldValues(page.FormValues)
	page.TruncationReasons = normalizeTruncationReasons(page.TruncationReasons)
	page.Truncated = page.Truncated || len(page.TruncationReasons) > 0
	var clipped bool
	page.URL, clipped = clip(page.URL, nativeMaxURL)
	page.Truncated = page.Truncated || clipped
	if clipped {
		page.TruncationReasons = appendReason(page.TruncationReasons, "field_char_limit")
	}
	page.Title, clipped = clip(page.Title, nativeMaxTitle)
	page.Truncated = page.Truncated || clipped
	if clipped {
		page.TruncationReasons = appendReason(page.TruncationReasons, "field_char_limit")
	}
	var textClipped bool
	page.Text, textClipped = clip(page.Text, nativeMaxTextChars)
	page.Truncated = page.Truncated || textClipped
	if textClipped {
		page.TruncationReasons = appendReason(page.TruncationReasons, "text_char_limit")
	}
	if len(page.Elements) > nativeMaxElements {
		page.Elements = page.Elements[:nativeMaxElements]
		page.Truncated = true
		page.TruncationReasons = appendReason(page.TruncationReasons, "element_limit")
		page.Limits.ReturnedElements = nativeMaxElements
	}
	for i := range page.Elements {
		page.Elements[i].Text, clipped = clip(page.Elements[i].Text, 200)
		page.Truncated = page.Truncated || clipped
		if clipped {
			page.TruncationReasons = appendReason(page.TruncationReasons, "text_char_limit")
		}
		page.Elements[i].Href, clipped = clip(page.Elements[i].Href, nativeMaxURL)
		page.Truncated = page.Truncated || clipped
		if clipped {
			page.TruncationReasons = appendReason(page.TruncationReasons, "field_char_limit")
		}
		page.Elements[i].Selector, clipped = clip(page.Elements[i].Selector, nativeMaxSelector)
		page.Truncated = page.Truncated || clipped
		if clipped {
			page.TruncationReasons = appendReason(page.TruncationReasons, "selector_char_limit")
		}
		if clipFieldValue(&page.Elements[i]) {
			page.Truncated = true
			page.TruncationReasons = appendReason(page.TruncationReasons, "field_char_limit")
		}
	}
	if page.Truncated && len(page.TruncationReasons) == 0 {
		page.TruncationReasons = []string{"unclassified_limit"}
	}
	if format == "text" {
		page.Elements = nil
	}
	return page, nil
}

func NativeResolveTarget(ctx context.Context, eval NativeEvaluator, selector string) (QualifiedTarget, error) {
	if err := validNativeCall(ctx, eval); err != nil {
		return QualifiedTarget{}, err
	}
	selector = strings.TrimSpace(selector)
	if selector == "" {
		return QualifiedTarget{}, &NativeReadError{Code: "invalid_request", cause: errors.New("empty selector")}
	}
	if len(selector) > nativeMaxSelector {
		return QualifiedTarget{}, &NativeReadError{Code: "invalid_request", cause: errors.New("selector exceeds bound")}
	}
	raw, nativeContext, err := eval(ctx, nil, nativeTargetExpression(selector))
	if err != nil {
		return QualifiedTarget{}, wrapNativeError(err)
	}
	if !nativeContext.Valid() {
		return QualifiedTarget{}, &NativeReadError{Code: "result_type", cause: errors.New("invalid native execution context")}
	}
	target, err := decodeNativeTarget(raw)
	if err != nil {
		return QualifiedTarget{}, err
	}
	target.Context = nativeContext
	target.ObservedAt = time.Now().UTC().Format(time.RFC3339Nano)
	target.URL, _ = clip(target.URL, nativeMaxURL)
	target.Title, _ = clip(target.Title, nativeMaxTitle)
	return target, nil
}

func validNativeCall(ctx context.Context, eval NativeEvaluator) error {
	if ctx == nil {
		return &NativeReadError{Code: "invalid_request", cause: errors.New("nil context")}
	}
	if eval == nil {
		return &NativeReadError{Code: "unavailable", cause: errors.New("nil native evaluator")}
	}
	if err := ctx.Err(); err != nil {
		return wrapNativeError(err)
	}
	return nil
}

func wrapNativeError(err error) error {
	if err == nil {
		return nil
	}
	code := "evaluation_failed"
	if errors.Is(err, context.DeadlineExceeded) {
		code = "timeout"
	} else if errors.Is(err, context.Canceled) {
		code = "cancelled"
	} else if coded, ok := err.(interface{ ReadErrorCode() string }); ok && coded.ReadErrorCode() != "" {
		code = coded.ReadErrorCode()
	}
	return &NativeReadError{Code: code, cause: err}
}

func normalizeTruncationReasons(input []string) []string {
	allowed := map[string]bool{"field_char_limit": true, "style_ancestor_limit": true, "text_char_limit": true,
		"text_node_limit": true, "node_visit_limit": true, "raw_text_scan_limit": true,
		"selector_depth_limit": true, "selector_sibling_limit": true, "selector_char_limit": true,
		"selector_incomplete": true, "element_limit": true}
	var output []string
	for _, reason := range input {
		if allowed[reason] {
			output = appendReason(output, reason)
		}
	}
	return output
}

func appendReason(reasons []string, reason string) []string {
	for _, existing := range reasons {
		if existing == reason {
			return reasons
		}
	}
	return append(reasons, reason)
}

func decodeNativeTarget(raw string) (QualifiedTarget, error) {
	var envelope struct {
		OK     bool   `json:"ok"`
		Error  string `json:"error"`
		URL    string `json:"url"`
		Title  string `json:"title"`
		Rect   Rect   `json:"rect"`
		Hazard string `json:"hazard"`
		Reason string `json:"reason"`
	}
	if strings.TrimSpace(raw) == "" {
		return QualifiedTarget{}, &NativeReadError{Code: "result_type", cause: errors.New("empty result")}
	}
	if err := json.Unmarshal([]byte(raw), &envelope); err != nil {
		return QualifiedTarget{}, &NativeReadError{Code: "result_type", cause: err}
	}
	if envelope.Error != "" || !envelope.OK {
		code := "evaluation_failed"
		if envelope.Error == "invalid_selector" {
			code = "invalid_request"
		}
		return QualifiedTarget{}, &NativeReadError{Code: code, cause: errors.New("target was not measurable")}
	}
	return QualifiedTarget{Target: Target{Rect: envelope.Rect, Hazard: envelope.Hazard, Reason: envelope.Reason}, URL: envelope.URL, Title: envelope.Title}, nil
}

func nativeLimits() ReadLimits {
	return ReadLimits{MaxNodes: nativeMaxNodes, MaxElements: nativeMaxElements, MaxTextChars: nativeMaxTextChars}
}

func normalizeLimits(limits ReadLimits) ReadLimits {
	defaults := nativeLimits()
	limits.MaxNodes = defaults.MaxNodes
	limits.MaxElements = defaults.MaxElements
	limits.MaxTextChars = defaults.MaxTextChars
	if limits.VisitedNodes < 0 || limits.VisitedNodes > nativeMaxPagedNodes {
		limits.VisitedNodes = nativeMaxPagedNodes
	}
	if limits.ReturnedElements < 0 || limits.ReturnedElements > nativeMaxElements {
		limits.ReturnedElements = nativeMaxElements
	}
	return limits
}

func clip(value string, limit int) (string, bool) {
	runes := []rune(value)
	if len(runes) <= limit {
		return value, false
	}
	return string(runes[:limit]), true
}
