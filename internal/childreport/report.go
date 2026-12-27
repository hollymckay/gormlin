// Package childreport provides bounded, provider-facing views of child results.
package childreport

import (
	"encoding/json"
	"strings"
	"unicode/utf8"

	"github.com/jeffpierce/gormlin/internal/seam"
)

const MaxReportBytes = 32 << 10

// FinalAssistantContent extracts the final assistant turn after its last tool
// boundary, preserving image object references beside text. Raw bytes and
// provider continuation data are discarded.
func FinalAssistantContent(response *seam.Content, turns *seam.WorkingTurnSequence, operationID seam.OpaqueID) (*seam.Content, bool) {
	if turns != nil {
		for i := len(turns.Turns) - 1; i >= 0; i-- {
			if turns.Turns[i].Role == seam.WorkingTurnAssistant {
				content := assistantReportBlocks(turns.Turns[i].Content, operationID)
				return &content, true
			}
		}
	}
	if response == nil {
		return nil, false
	}
	content := assistantReportBlocks(*response, operationID)
	return &content, false
}

func assistantReportBlocks(content seam.Content, operationID seam.OpaqueID) seam.Content {
	start := 0
	for i, block := range content.Blocks {
		if block.Type == seam.ContentBlockToolUse || block.Type == seam.ContentBlockToolResult {
			start = i + 1
		}
	}
	return presentationBlocks(seam.Content{Blocks: content.Blocks[start:]}, operationID)
}

// FinalAssistantContentForResult resolves the exact report when the provider
// supplied one, or the compatibility final turn for older retained results.
// The bool mirrors FinalTextForResult's distinction between absent and empty.
func FinalAssistantContentForResult(result *seam.Result) (*seam.Content, bool) {
	if result == nil {
		return nil, false
	}
	if result.FinalAssistantReport != nil {
		content, err := AssistantReportContent(result)
		if err != nil || content == nil {
			return nil, true
		}
		return content, true
	}
	if result.ActualBinding != nil && result.ActualBinding.ExecutionMode == seam.ExecutionModeNativeAgent {
		return nil, true
	}
	return FinalAssistantContent(result.Response, result.WorkingTurns, result.OperationID)
}

// BoundUTF8 caps a final report by bytes without emitting invalid UTF-8.
func BoundUTF8(s string, max int) (string, bool) {
	if max <= 0 || len(s) <= max {
		return s, false
	}
	cut := max
	for cut > 0 && !utf8.ValidString(s[:cut]) {
		cut--
	}
	return s[:cut], true
}

// CompactProviderView recognizes the host-owned child-result envelope in each
// text block. Once recognized, it always returns a bounded safe projection,
// whose blocks have the author of the block they replace.
func CompactProviderView(content seam.Content) seam.Content {
	out := seam.Content{Blocks: make([]seam.ContentBlock, 0, len(content.Blocks))}
	for _, block := range content.Blocks {
		if block.Type != seam.ContentBlockText {
			out.Blocks = append(out.Blocks, block)
			continue
		}
		if compact, images, recognized := projectEnvelope([]byte(block.Text)); recognized {
			out.Blocks = append(out.Blocks, seam.ContentBlock{Type: seam.ContentBlockText, Text: compact, InboxOrigin: block.InboxOrigin})
			for _, image := range images {
				image.InboxOrigin = block.InboxOrigin
				out.Blocks = append(out.Blocks, image)
			}
		} else {
			out.Blocks = append(out.Blocks, block)
		}
	}
	return out
}

type compactCoordinate struct {
	ConversationID  string `json:"conversation_id,omitempty"`
	StandingAgentID string `json:"standing_agent_id,omitempty"`
}
type compactSource struct {
	Kind        string `json:"kind,omitempty"`
	OperationID string `json:"operation_id,omitempty"`
	ReceiptID   string `json:"receipt_id,omitempty"`
}
type compactError struct {
	Code         string `json:"code,omitempty"`
	Message      string `json:"message,omitempty"`
	CauseSource  string `json:"cause_source,omitempty"`
	CauseType    string `json:"cause_type,omitempty"`
	CauseMessage string `json:"cause_message,omitempty"`
}
type compactHold struct {
	ID     string `json:"hold_id,omitempty"`
	Reason string `json:"reason,omitempty"`
}
type compactObservation struct {
	ResultID          string            `json:"result_id,omitempty"`
	ReceiptID         string            `json:"receipt_id,omitempty"`
	ChildWorkOriginID string            `json:"child_work_origin_id,omitempty"`
	Child             compactCoordinate `json:"child,omitempty"`
	Parent            compactCoordinate `json:"parent,omitempty"`
	Source            compactSource     `json:"source,omitempty"`
	Outcome           seam.Outcome      `json:"outcome,omitempty"`
	Response          *seam.Content     `json:"response,omitempty"`
	Error             *compactError     `json:"error,omitempty"`
	Hold              *compactHold      `json:"hold,omitempty"`
	ReportTruncated   bool              `json:"report_truncated,omitempty"`
	ReportNote        string            `json:"report_note,omitempty"`
	// FinalText and FinalTextNote state, when the child delivered no finished
	// answer, that fact and why; QuietTurns counts the turns the child ended
	// without text while its own work ran, recorded without waking the parent.
	FinalText     string        `json:"final_text,omitempty"`
	FinalTextNote string        `json:"final_text_note,omitempty"`
	QuietTurns    *compactQuiet `json:"quiet_turns,omitempty"`
}
type compactQuiet struct {
	Count        int    `json:"count"`
	LastResultID string `json:"last_result_id,omitempty"`
	Note         string `json:"note,omitempty"`
}

// deliveryFacts are the host's delivery-only facts beside the observation.
type deliveryFacts struct {
	Transcript *struct {
		FinalText     string `json:"final_text"`
		FinalTextNote string `json:"final_text_note"`
	} `json:"transcript"`
	QuietTurns *compactQuiet `json:"quiet_turns"`
}

type compactEnvelope struct {
	SchemaVersion   string             `json:"schema_version"`
	ProjectionError string             `json:"projection_error,omitempty"`
	Observation     compactObservation `json:"observation"`
}

const maxProviderProjectionBytes = MaxReportBytes + 8192

func projectEnvelope(raw []byte) (string, []seam.ContentBlock, bool) {
	var env map[string]json.RawMessage
	if json.Unmarshal(raw, &env) != nil {
		marker := `"schema_version":"` + seam.ChildResultInputSchema + `"`
		if !strings.Contains(string(raw), marker) {
			return "", nil, false
		}
		return malformedProjection(), nil, true
	}
	var schema string
	if json.Unmarshal(env["schema_version"], &schema) != nil || schema != seam.ChildResultInputSchema {
		return "", nil, false
	}
	var observation seam.ChildResultObservation
	if json.Unmarshal(env["observation"], &observation) != nil {
		return malformedProjection(), nil, true
	}
	var report *seam.Content
	if observation.FinalAssistantReport != nil {
		if observation.FinalAssistantContent != nil {
			content := presentationBlocks(*observation.FinalAssistantContent, observation.Source.OperationID)
			report = &content
		}
	} else {
		// Historical envelopes without an exact report reference keep the
		// compatibility projection; new native observations are explicit.
		report, _ = FinalAssistantContent(observation.Response, nil, observation.Source.OperationID)
	}
	var text string
	var images []seam.ContentBlock
	if report != nil {
		text = textBlocks(*report)
		images = ImageReferences(*report)
	}
	text, truncated := BoundUTF8(text, MaxReportBytes)
	projected := compactObservation{
		ResultID: bounded(observation.ResultID, 512), ReceiptID: bounded(observation.ReceiptID, 512),
		ChildWorkOriginID: bounded(observation.ChildWorkOriginID, 512), Child: compactCoordinate{
			ConversationID: bounded(observation.Child.ConversationID, 512), StandingAgentID: bounded(observation.Child.StandingAgentID, 512)},
		Parent:  compactCoordinate{ConversationID: bounded(observation.Parent.ConversationID, 512), StandingAgentID: bounded(observation.Parent.StandingAgentID, 512)},
		Source:  compactSource{Kind: boundedString(observation.Source.Kind, 128), OperationID: bounded(observation.Source.OperationID, 512), ReceiptID: bounded(observation.Source.ReceiptID, 512)},
		Outcome: observation.Outcome, ReportTruncated: truncated,
	}
	if text != "" {
		response := seam.TextContent(text)
		projected.Response = &response
	}
	projectDeliveryFacts(&projected, env["observation"])
	if truncated {
		projected.ReportNote = "Final report truncated at 32 KiB; retrieve by result_id and child conversation_id."
	}
	if e := observation.Error; e != nil {
		projected.Error = &compactError{Code: boundedString(string(e.Code), 128), Message: boundedString(e.Message, 1024),
			CauseSource: boundedString(e.UnderlyingCause.Source, 128), CauseType: boundedString(e.UnderlyingCause.Type, 128),
			CauseMessage: boundedString(e.UnderlyingCause.Message, 1024)}
	}
	if h := observation.Hold; h != nil {
		projected.Hold = &compactHold{ID: boundedString(h.HoldID, 256), Reason: boundedString(h.Reason, 1024)}
	}
	compact, err := json.Marshal(compactEnvelope{SchemaVersion: schema, Observation: projected})
	if err == nil && len(compact) <= maxProviderProjectionBytes {
		return string(compact), images, true
	}
	// Defensive overflow fallback keeps only retrieval coordinates and outcome.
	fallback := compactEnvelope{SchemaVersion: schema, ProjectionError: "metadata exceeded the compact projection bound; details omitted",
		Observation: compactObservation{ResultID: projected.ResultID, ReceiptID: projected.ReceiptID,
			ChildWorkOriginID: projected.ChildWorkOriginID, Child: projected.Child, Parent: projected.Parent,
			Outcome: projected.Outcome, ReportTruncated: true,
			ReportNote: "Full result remains available by result_id and child conversation_id."}}
	compact, _ = json.Marshal(fallback)
	if len(compact) > maxProviderProjectionBytes {
		compact = []byte(malformedProjection())
	}
	return string(compact), images, true
}

func malformedProjection() string {
	return `{"schema_version":"` + seam.ChildResultInputSchema + `","projection_error":"recognized child result envelope was malformed; inspect the retained result","observation":{"report_truncated":true,"report_note":"No completion is asserted. Retrieve the retained child result by work_origin_id and child conversation_id."}}`
}

func bounded(id seam.OpaqueID, max int) string { return boundedString(string(id), max) }
func boundedString(s string, max int) string {
	if len(s) <= max {
		return s
	}
	cut := max
	for cut > 0 && !utf8.ValidString(s[:cut]) {
		cut--
	}
	return s[:cut]
}

// projectDeliveryFacts carries the delivery facts a parent acts on: that the
// child delivered no finished answer, and how many quiet turns this delivery
// folds. A finished answer adds nothing, so its projection is unchanged.
func projectDeliveryFacts(projected *compactObservation, raw json.RawMessage) {
	var facts deliveryFacts
	if json.Unmarshal(raw, &facts) != nil {
		return
	}
	if t := facts.Transcript; t != nil && t.FinalText != "" && t.FinalText != "present" {
		projected.FinalText = boundedString(t.FinalText, 16)
		projected.FinalTextNote = boundedString(t.FinalTextNote, 1024)
	}
	if q := facts.QuietTurns; q != nil && q.Count > 0 {
		projected.QuietTurns = &compactQuiet{Count: q.Count, LastResultID: boundedString(q.LastResultID, 512), Note: boundedString(q.Note, 512)}
	}
}
