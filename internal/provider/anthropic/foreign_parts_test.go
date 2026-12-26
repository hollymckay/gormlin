package anthropic

import (
	"strings"
	"testing"

	"github.com/jeffpierce/gormlin/internal/provider/switchtest"
	"github.com/jeffpierce/gormlin/internal/seam"
)

// encodeChat builds the body in the live codec's steps
// (cmd/gormlin anthropicRequestCodec): transcript projection, then the
// current input, then the request builder.
func encodeChat(req seam.DispatchRequest) (string, BuildReport, error) {
	turns, _ := ProjectTranscriptHistory(TurnsFromTranscript(req.History), req.Binding)
	if req.WorkingTurns != nil {
		turns = append(turns, TurnsFromWorkingSequence(*req.WorkingTurns)...)
	} else {
		turns = append(turns, TurnsFromCanonical(req.Command.Input)...)
	}
	limit := 1024
	raw, report, err := BuildAPIRequestReport(RequestInput{Model: req.Binding.VendorModelID, Binding: req.Binding,
		Capabilities: req.RouteModel.Capabilities, MaxTokens: limit, Messages: turns, EnablePromptCache: true})
	return string(raw), report, err
}

// Jeff's Assistant chat, 2026-12-23: a chat that ran on Gemini was switched to
// Claude and every turn was refused before sending, because Gemini signs text
// and tool calls too.
func TestChatFromAnotherProviderContinuesOnClaude(t *testing.T) {
	for name, sources := range map[string][]string{"gemini": {"gemini"}, "openai": {"openai"}, "both": {"gemini", "openai"}} {
		t.Run(name, func(t *testing.T) {
			wire, report, err := encodeChat(switchtest.Request(switchtest.Binding("anthropic"), sources...))
			if err != nil {
				t.Fatalf("refused: %v", err)
			}
			switchtest.CheckForeign(t, wire, sources...)
			if strings.Contains(wire, `"text":""`) {
				t.Errorf("Claude refuses an empty text block: %s", wire)
			}
			if name != "openai" && (!strings.Contains(wire, switchtest.ImageData) || report.Omitted.ForeignParts != 5 || report.Omitted.EmptyText != 2) {
				t.Errorf("Gemini image or omission counts wrong: %+v %s", report.Omitted, wire)
			}
		})
	}
}
