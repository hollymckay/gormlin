package message

import (
	"context"
	"log/slog"
	"strings"
	"unicode/utf8"

	"github.com/jeffpierce/gormlin/internal/diag"
	"github.com/jeffpierce/gormlin/internal/seam"
)

// palacePreviousReadBytes bounds what is copied out of one previous message
// before seam.PalacePreviousTurn.QueryText cuts it to its final size.
const palacePreviousReadBytes = 2 * seam.PalacePreviousTurnMaxBytes

// palacePreviousShapeReadBytes bounds the assistant text the shape cue reads
// from the previous entry (the whole reply, not the tail QueryText keeps).
const palacePreviousShapeReadBytes = 64 * 1024

// rolloverProducerKind is the provenance the conversation owner writes on a
// successor's first entry, the controlled-compaction handoff
// (conversation/context_rollover_handoff_entry.go).
const rolloverProducerKind = "context.rollover"

// palacePreviousTurn is the turn before the current message, from the history
// this turn already loaded: after an in-place controlled compaction that
// covers the current head it is the handoff; otherwise the last committed
// pair (in a rolled-over successor that is the handoff entry). Credential-
// shaped spans are masked before the text leaves this package. A first turn
// returns the zero value, which leaves the whiff exactly as it was.
func (a *Authority) palacePreviousTurn(ctx context.Context, log *slog.Logger, level slog.Level, history seam.Transcript) seam.PalacePreviousTurn {
	if handoff, ok := a.palaceHandoffPrevious(ctx, log, level, history.Conversation); ok {
		return handoff
	}
	if len(history.Entries) == 0 {
		return seam.PalacePreviousTurn{}
	}
	entry := history.Entries[len(history.Entries)-1]
	source := seam.PalacePreviousSourceTurn
	if entry.Provenance != nil && entry.Provenance.ProducerKind == rolloverProducerKind {
		source = seam.PalacePreviousSourceHandoff
	}
	user, _, _ := palaceHumanPromptBounded(seam.SendCommand{Input: entry.Input, InboxBatch: entry.InboxItems})
	previous := seam.PalacePreviousTurn{Source: source, User: palacePreviousMasked(headText(user, palacePreviousReadBytes)),
		Assistant: palacePreviousMasked(assistantTail(entry, palacePreviousReadBytes))}
	if source == seam.PalacePreviousSourceTurn {
		// The shape cue predicts a format lesson from the agent's own reply;
		// the lesson itself is worded for the correction that follows it.
		reply := assistantText(entry, palacePreviousShapeReadBytes)
		prior := 0
		if len(history.Entries) >= 2 {
			prior = len(assistantText(history.Entries[len(history.Entries)-2], palacePreviousShapeReadBytes))
		}
		previous.Shape = seam.PalaceReplyShape(reply, prior)
		listLines, bold := seam.PalaceReplyShapeCounts(reply)
		log.Log(ctx, level, "message: automatic Palace previous-turn shape", "decision_point", "palace_context",
			"list_lines", listLines, "bold", bold, "chars", len(reply), "prior_chars", prior, "cue_emitted", previous.Shape != "")
	}
	return previous
}

// palaceHandoffPrevious reports the in-place handoff when the conversation's
// current head is the one the handoff checkpoint covers (no turn since).
func (a *Authority) palaceHandoffPrevious(ctx context.Context, log *slog.Logger, level slog.Level, c seam.Conversation) (seam.PalacePreviousTurn, bool) {
	reader, ok := a.store.(seam.ContextCheckpointProjectionReader)
	if !ok || c.ConversationID == "" || c.HeadID == "" {
		return seam.PalacePreviousTurn{}, false
	}
	checkpoint, err := reader.ReadContextCheckpointProjection(ctx, seam.ConversationCoordinate{ConversationID: c.ConversationID,
		StandingAgentID: c.StandingAgentID, HeadID: c.HeadID, Generation: c.Generation})
	if err != nil {
		if ctx.Err() == nil {
			log.Log(ctx, level, "message: automatic Palace previous-turn handoff unreadable", "decision_point", "palace_context",
				"conversation_id", c.ConversationID, "cause_type", "checkpoint_read_unavailable", "cause", err.Error(),
				"effect", "the whiff uses the last committed turn as the previous context")
		}
		return seam.PalacePreviousTurn{}, false
	}
	if checkpoint == nil || checkpoint.Trigger != handoffCheckpointTrigger || checkpoint.CoveredGeneration != c.Generation {
		return seam.PalacePreviousTurn{}, false
	}
	return seam.PalacePreviousTurn{Source: seam.PalacePreviousSourceHandoff,
		User: palacePreviousMasked(headText(checkpoint.Summary, palacePreviousReadBytes))}, true
}

// assistantTail is the end of the entry's assistant text: its working turns'
// assistant text when retained, else its response, at most limit bytes.
func assistantTail(entry seam.TranscriptEntry, limit int) string {
	var parts []string
	size := 0
	add := func(content seam.Content) bool {
		for i := len(content.Blocks) - 1; i >= 0 && size < limit; i-- {
			if block := content.Blocks[i]; block.Type == seam.ContentBlockText && strings.TrimSpace(block.Text) != "" {
				parts = append(parts, block.Text)
				size += len(block.Text) + 1
			}
		}
		return size < limit
	}
	if entry.WorkingTurns != nil {
		for i := len(entry.WorkingTurns.Turns) - 1; i >= 0; i-- {
			if turn := entry.WorkingTurns.Turns[i]; turn.Role == seam.WorkingTurnAssistant && !add(turn.Content) {
				break
			}
		}
	} else if entry.Response != nil {
		add(*entry.Response)
	}
	for i, j := 0, len(parts)-1; i < j; i, j = i+1, j-1 {
		parts[i], parts[j] = parts[j], parts[i]
	}
	text := strings.Join(parts, "\n")
	if len(text) <= limit {
		return text
	}
	cut := len(text) - limit
	for cut < len(text) && !utf8.RuneStart(text[cut]) {
		cut++
	}
	return text[cut:]
}

// assistantText is the entry's assistant text: every working turn's
// assistant text blocks in order when retained, else its response, at most
// limit bytes from the start (the end is dropped). The shape cue reads it
// whole; it is never rendered to the model.
func assistantText(entry seam.TranscriptEntry, limit int) string {
	var parts []string
	size := 0
	add := func(content seam.Content) {
		for _, block := range content.Blocks {
			if size >= limit {
				return
			}
			if block.Type == seam.ContentBlockText && strings.TrimSpace(block.Text) != "" {
				parts = append(parts, block.Text)
				size += len(block.Text) + 1
			}
		}
	}
	if entry.WorkingTurns != nil {
		for _, turn := range entry.WorkingTurns.Turns {
			if turn.Role == seam.WorkingTurnAssistant {
				add(turn.Content)
			}
		}
	} else if entry.Response != nil {
		add(*entry.Response)
	}
	return headText(strings.Join(parts, "\n"), limit)
}

// headText is text's first limit bytes, cut on a rune boundary.
func headText(text string, limit int) string {
	if len(text) <= limit {
		return text
	}
	cut := limit
	for cut > 0 && !utf8.RuneStart(text[cut]) {
		cut--
	}
	return text[:cut]
}

func palacePreviousMasked(text string) string {
	masked, _ := diag.RedactTextPreservingLength(text)
	return masked
}
