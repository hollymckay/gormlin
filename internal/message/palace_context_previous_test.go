package message

import (
	"context"
	"io"
	"log/slog"
	"strings"
	"testing"

	"github.com/jeffpierce/gormlin/internal/seam"
)

// The whiff's previous-turn context is the last committed pair: the user
// message and the end of the assistant's text (tool turns skipped), with
// credential-shaped spans masked; a rolled-over successor's first entry is
// the handoff; a first turn has none.
func TestPalacePreviousTurnFromHistory(t *testing.T) {
	a := &Authority{}
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	if got := a.palacePreviousTurn(context.Background(), log, slog.LevelInfo, seam.Transcript{}); got.QueryText() != "" {
		t.Fatalf("first turn produced context: %+v", got)
	}
	key := "sk-ant-api03-" + strings.Repeat("Vx9", 30)
	entry := seam.TranscriptEntry{Input: seam.TextContent("A or B, which is staler?"),
		WorkingTurns: &seam.WorkingTurnSequence{Turns: []seam.WorkingTurn{
			{Role: seam.WorkingTurnUser, Content: seam.TextContent("A or B, which is staler?")},
			{Role: seam.WorkingTurnAssistant, Content: seam.TextContent("Checking the projection. " + key)},
			{Role: seam.WorkingTurnUser, Content: seam.TextContent("tool result body")},
			{Role: seam.WorkingTurnAssistant, Content: seam.TextContent("Options: A) stored edges B) projection C) hybrid")},
		}}}
	got := a.palacePreviousTurn(context.Background(), log, slog.LevelInfo, seam.Transcript{Entries: []seam.TranscriptEntry{entry}})
	text := got.QueryText()
	if got.Source != seam.PalacePreviousSourceTurn || !strings.HasPrefix(text, "A or B") || !strings.HasSuffix(text, "C) hybrid") ||
		strings.Contains(text, "tool result body") || strings.Contains(text, key) {
		t.Fatalf("previous turn = %+v", got)
	}
	entry.Provenance = &seam.TranscriptProvenance{ProducerKind: rolloverProducerKind}
	if got := a.palacePreviousTurn(context.Background(), log, slog.LevelInfo, seam.Transcript{Entries: []seam.TranscriptEntry{entry}}); got.Source != seam.PalacePreviousSourceHandoff {
		t.Fatalf("rollover handoff entry source = %q", got.Source)
	}
}

// The shape cue comes from the agent's own last reply: four bullets fire it,
// a plain reply leaves it empty, and it rides last on the query.
func TestPalacePreviousTurnShape(t *testing.T) {
	a := &Authority{}
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	history := func(reply string) seam.Transcript {
		prior, last := seam.TextContent("a first plain answer"), seam.TextContent(reply)
		return seam.Transcript{Entries: []seam.TranscriptEntry{
			{Input: seam.TextContent("first question"), Response: &prior},
			{Input: seam.TextContent("second question"), Response: &last},
		}}
	}
	got := a.palacePreviousTurn(context.Background(), log, slog.LevelInfo, history("- one\n- two\n- three\n- four"))
	if !strings.Contains(got.Shape, "4 bullet or numbered list lines") || !strings.HasSuffix(got.QueryText(), "\n"+got.Shape) {
		t.Fatalf("bullet reply shape = %q, query = %q", got.Shape, got.QueryText())
	}
	plain := a.palacePreviousTurn(context.Background(), log, slog.LevelInfo, history("Done, the projection is current."))
	if plain.Shape != "" {
		t.Fatalf("plain reply shape = %q, want empty", plain.Shape)
	}
}
