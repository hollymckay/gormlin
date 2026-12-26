package dagcontrol_test

import (
	"strings"

	"github.com/jeffpierce/gormlin/internal/seam"
)

// agentSteersNative steers a native worker. The parent chat runs on the same
// native route, so its scripted turn carries the call and its text at once.
func (s *steerRig) agentSteersNative(id seam.OpaqueID) {
	s.t.Helper()
	s.wantCut(s.agentSteers(s.operation(id, "play"), newWay))
}

// wantInterruptedCommandInChat checks that the cut turn's text and call are in
// the worker's chat and the call reads as not finished.
func (s *steerRig) wantInterruptedCommandInChat(conversation seam.OpaqueID) {
	s.t.Helper()
	transcript, err := s.conversations.LoadTranscript(s.ctx, conversation)
	if err != nil || len(transcript.Entries) != 2 {
		s.t.Fatalf("transcript: %v, %d entries", err, len(transcript.Entries))
	}
	first := transcript.Entries[0]
	text, called, failed := false, false, false
	for _, b := range first.Response.Blocks {
		text = text || strings.Contains(b.Text, "Building now.")
		called = called || b.ToolCall != nil && b.ToolCall.Name == "run_command"
		failed = failed || b.ToolResult != nil && b.ToolResult.IsError
	}
	if !text || !called || !failed {
		s.t.Fatalf("the interrupted turn in the chat: text %v, call %v, error result %v, outcome %q", text, called, failed, first.Outcome)
	}
}
