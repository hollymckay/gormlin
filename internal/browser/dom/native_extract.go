package dom

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"log/slog"
	"strings"
	"time"

	"github.com/jeffpierce/gormlin/internal/seam"
)

const (
	// ExtractContentCapBytes bounds one extraction's content (UTF-8 bytes of
	// the text plus the encoded elements). A bigger page is refused with
	// size_limit and its measured size, never cut.
	ExtractContentCapBytes = 8 << 20
	// ExtractWalkBudget bounds the page-side walk. It must stay under the
	// bridge's 5 s per-read deadline (internal/browser/cef/read_context.go).
	ExtractWalkBudget = 3 * time.Second
	// extractChunkUnits is one pull's payload in UTF-16 units: under the
	// renderer bridge's READ_RESULT_CAP of 128*1024 units
	// (internal/browser/cef/shim_read_render_private.h) with room for the
	// "+<end>;" prefix.
	extractChunkUnits = 120 * 1024
	// extractHolderTTL is how long the page keeps an unpulled walk result.
	extractHolderTTL = 30 * time.Second
	// extractMaxPayloadUnits bounds what the host will pull: JSON escaping
	// can grow content (a control character becomes six units).
	extractMaxPayloadUnits = 6*ExtractContentCapBytes + 64*1024

	ExtractKindText     = "text"
	ExtractKindElements = "elements"
)

// ExtractRequest names one full extraction. Selector "" reads what read_page
// reads today: the readable root for text, the whole document for elements.
// A selector scopes both to the first matching element.
type ExtractRequest struct {
	Kind     string
	Selector string
}

// ExtractStats is the walk and transfer measurement. Nothing here is page text.
type ExtractStats struct {
	VisitedNodes     int   `json:"visited_nodes"`
	DocumentElements int   `json:"document_elements"`
	WalkMS           int64 `json:"walk_ms"`
	ContentBytes     int64 `json:"content_bytes"`
	MeasuredComplete bool  `json:"measured_complete"`
	// DeepTextNodesSkipped counted text dropped by the old 16-ancestor
	// visibility limit. readableElement has no depth limit, so it is always 0;
	// it stays on the wire so a nonzero value would show a regression.
	DeepTextNodesSkipped int   `json:"deep_text_nodes_skipped"`
	Elements             int   `json:"elements"`
	RootScanLimited      bool  `json:"root_scan_limited"`
	PayloadUnits         int   `json:"payload_units"`
	Chunks               int   `json:"chunks"`
	TransferMS           int64 `json:"transfer_ms"`
}

// Extraction is one whole read of the page, taken in one walk.
type Extraction struct {
	Kind               string                  `json:"kind"`
	Context            seam.BrowserReadContext `json:"execution_context"`
	URL                string                  `json:"url"`
	Title              string                  `json:"title"`
	DocumentReadyState string                  `json:"document_ready_state"`
	Selector           string                  `json:"selector,omitempty"`
	MatchCount         int                     `json:"match_count,omitempty"`
	RootTag            string                  `json:"root_tag"`
	Text               string                  `json:"text"`
	Elements           []SnapshotElement       `json:"elements,omitempty"`
	Viewport           *ViewportGeometry       `json:"viewport,omitempty"`
	FormValues         FieldValues             `json:"form_values"`
	// LabelClips names the per-element label bounds that applied (an
	// element's text label is 200 characters, as in read_page).
	LabelClips []string     `json:"label_clips,omitempty"`
	Stats      ExtractStats `json:"stats"`
	TakenAt    time.Time    `json:"taken_at"`
}

type extractHeader struct {
	Error              string            `json:"error"`
	Stage              string            `json:"stage"`
	URL                string            `json:"url"`
	Title              string            `json:"title"`
	DocumentReadyState string            `json:"document_ready_state"`
	Viewport           *ViewportGeometry `json:"viewport"`
	MatchCount         int               `json:"match_count"`
	RootTag            string            `json:"root_tag"`
	Stats              ExtractStats      `json:"stats"`
	FormValues         FieldValues       `json:"form_values"`
	LabelClips         []string          `json:"label_clips"`
	CapBytes           int               `json:"cap_bytes"`
	BudgetMS           int64             `json:"budget_ms"`
	PayloadUnits       int               `json:"payload_units"`
	PayloadHash        uint32            `json:"payload_hash"`
}

// NativeExtract walks the page once and returns its whole content. The walk
// result is pulled from the page in chunks pinned to the renderer context
// that ran the walk, so a navigation mid-transfer fails as stale_context
// instead of mixing documents.
func NativeExtract(ctx context.Context, eval NativeEvaluator, req ExtractRequest, expected *seam.BrowserReadContext, origins FilledOrigins) (Extraction, error) {
	started := time.Now()
	result, err := nativeExtract(ctx, eval, req, expected, origins)
	if err != nil {
		logExtractRefusal(ctx, req.Kind, req.Selector, err, started)
		return Extraction{}, err
	}
	// DEBUG: the calling tool owns the call's one INFO and carries these facts.
	slog.DebugContext(ctx, "browser extraction completed", "module", "browser", "kind", result.Kind,
		"selector", selectorForLog(req.Selector), "match_count", result.MatchCount, "root_tag", result.RootTag,
		"content_bytes", result.Stats.ContentBytes, "text_bytes", len(result.Text), "elements", len(result.Elements),
		"visited_nodes", result.Stats.VisitedNodes, "document_elements", result.Stats.DocumentElements,
		"deep_text_nodes_skipped", result.Stats.DeepTextNodesSkipped, "walk_ms", result.Stats.WalkMS,
		"payload_units", result.Stats.PayloadUnits, "chunks", result.Stats.Chunks, "transfer_ms", result.Stats.TransferMS,
		"elapsed_ms", time.Since(started).Milliseconds())
	return result, nil
}

func nativeExtract(ctx context.Context, eval NativeEvaluator, req ExtractRequest, expected *seam.BrowserReadContext, origins FilledOrigins) (Extraction, error) {
	if err := validNativeCall(ctx, eval); err != nil {
		return Extraction{}, err
	}
	if expected != nil && !expected.Valid() {
		return Extraction{}, &NativeReadError{Code: "invalid_request", cause: errors.New("invalid expected native execution context")}
	}
	if req.Kind != ExtractKindText && req.Kind != ExtractKindElements {
		return Extraction{}, &NativeReadError{Code: "invalid_request", cause: errors.New("unsupported extraction kind")}
	}
	if len(req.Selector) > nativeMaxSelector || (req.Selector != "" && strings.TrimSpace(req.Selector) == "") {
		return Extraction{}, &ExtractError{Code: ExtractSelectorInvalid, Kind: req.Kind, Stage: "request"}
	}
	token, err := extractToken()
	if err != nil {
		return Extraction{}, &NativeReadError{Code: "unavailable", cause: err}
	}
	raw, nativeContext, err := eval(ctx, expected, nativeExtractExpression(req.Kind, req.Selector, token, origins))
	if err != nil {
		return Extraction{}, wrapNativeError(err)
	}
	if !nativeContext.Valid() {
		return Extraction{}, &NativeReadError{Code: "result_type", cause: errors.New("invalid native execution context")}
	}
	if expected != nil && nativeContext != *expected {
		return Extraction{}, &NativeReadError{Code: "stale_context", cause: errors.New("native evaluator returned an unexpected context")}
	}
	var head extractHeader
	if err := json.Unmarshal([]byte(raw), &head); err != nil {
		return Extraction{}, &NativeReadError{Code: "result_type", cause: err}
	}
	if head.Error != "" {
		return Extraction{}, headerRefusal(req.Kind, head)
	}
	if head.Viewport != nil && !head.Viewport.valid() {
		return Extraction{}, &NativeReadError{Code: "result_type", cause: errors.New("non-finite page viewport measurement")}
	}
	slog.DebugContext(ctx, "browser extraction walked", "module", "browser", "kind", req.Kind,
		"visited_nodes", head.Stats.VisitedNodes, "document_elements", head.Stats.DocumentElements,
		"walk_ms", head.Stats.WalkMS, "content_bytes", head.Stats.ContentBytes, "elements", head.Stats.Elements,
		"payload_units", head.PayloadUnits, "root_tag", head.RootTag, "match_count", head.MatchCount,
		"browser_id", nativeContext.BrowserID, "context_id", nativeContext.ContextID)
	transferStarted := time.Now()
	payload, chunks, err := pullExtraction(ctx, eval, nativeContext, token, head)
	if err != nil {
		releaseExtraction(ctx, eval, nativeContext, token)
		return Extraction{}, err
	}
	return buildExtraction(req, head, nativeContext, payload, chunks, time.Since(transferStarted))
}

func extractToken() (string, error) {
	var buf [16]byte
	if _, err := rand.Read(buf[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(buf[:]), nil
}

func headerRefusal(kind string, head extractHeader) error {
	e := &ExtractError{Code: head.Error, Kind: kind, Stage: head.Stage, MeasuredBytes: head.Stats.ContentBytes,
		MeasuredComplete: head.Stats.MeasuredComplete, CapBytes: head.CapBytes, BudgetMS: head.BudgetMS,
		VisitedNodes: head.Stats.VisitedNodes, DocumentElements: head.Stats.DocumentElements,
		WalkMS: head.Stats.WalkMS, MatchCount: head.MatchCount}
	switch head.Error {
	case ExtractSizeLimit:
		e.Stage, e.CapBytes = "walk", ExtractContentCapBytes
	case ExtractTimeBudget:
		e.Stage, e.BudgetMS = "walk", ExtractWalkBudget.Milliseconds()
	case ExtractSelectorNoMatch, ExtractSelectorInvalid:
	default:
		e.Code, e.cause = "evaluation_failed", errors.New("page script failed at stage "+clipStage(head.Stage))
	}
	return e
}

func clipStage(stage string) string {
	value, _ := clip(stage, 32)
	return value
}

func buildExtraction(req ExtractRequest, head extractHeader, nativeContext seam.BrowserReadContext,
	payload string, chunks int, transfer time.Duration) (Extraction, error) {
	var body struct {
		Text     string            `json:"text"`
		Elements []SnapshotElement `json:"elements"`
	}
	if err := json.Unmarshal([]byte(payload), &body); err != nil {
		return Extraction{}, &ExtractError{Code: ExtractTransferCorrupt, Kind: req.Kind, Stage: "decode", cause: err}
	}
	out := Extraction{Kind: req.Kind, Context: nativeContext, DocumentReadyState: head.DocumentReadyState,
		Selector: req.Selector, MatchCount: head.MatchCount, Viewport: head.Viewport, Text: body.Text,
		Elements: body.Elements, FormValues: normalizeFieldValues(head.FormValues),
		LabelClips: normalizeTruncationReasons(head.LabelClips), Stats: head.Stats, TakenAt: time.Now().UTC()}
	out.RootTag, _ = clip(head.RootTag, 64)
	out.URL = head.URL // whole: the site rules check it, and a cut one may not parse
	out.Title, _ = clip(head.Title, nativeMaxTitle)
	if out.DocumentReadyState == "" {
		out.DocumentReadyState = "unavailable"
	}
	for i := range out.Elements {
		element := &out.Elements[i]
		element.Text, _ = clip(element.Text, 200)
		element.Href, _ = clip(element.Href, nativeMaxURL)
		element.Selector, _ = clip(element.Selector, nativeMaxSelector)
		if clipFieldValue(element) {
			out.LabelClips = appendReason(out.LabelClips, "field_char_limit")
		}
	}
	out.Stats.PayloadUnits, out.Stats.Chunks, out.Stats.TransferMS = head.PayloadUnits, chunks, transfer.Milliseconds()
	return out, nil
}
