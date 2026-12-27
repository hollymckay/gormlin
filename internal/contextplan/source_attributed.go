package contextplan

import (
	"time"

	"github.com/jeffpierce/gormlin/internal/seam"
)

// Authors the attributed source names, so a brief quotes as the user's only
// what the operator actually wrote (a delegating parent agent is inbox:agent,
// like any other agent; there is no separate delegator author). A tool result
// riding a user-role row, an inbox delivery from an agent or job, and text the
// host cannot place are never "operator".
const (
	AuthorOperator   = "operator"
	AuthorAssistant  = "assistant"
	AuthorToolResult = "tool_result"
	AuthorUnknown    = "unknown"
)

type sourceRows struct {
	entry func(seam.TranscriptEntry) any
	turns func([]seam.WorkingTurn) any
}

func rowsFor(view string) sourceRows {
	if view == SourceViewAttributed || view == SourceViewOnce {
		renderer := attributedRenderer{once: view == SourceViewOnce}
		return sourceRows{entry: renderer.entry,
			turns: func(ts []seam.WorkingTurn) any { return renderer.turns(ts, AuthorUnknown) }}
	}
	return sourceRows{entry: sourceEntry, turns: sourceTurns}
}

type attributedRenderer struct{ once bool }

// entry is a committed row with its input author and the time its
// input was accepted (else committed). Working rows carry no time of their own.
func (r attributedRenderer) entry(e seam.TranscriptEntry) any {
	author := InputAuthor(e.Provenance)
	out := map[string]any{"kind": "committed_entry", "generation": e.ConversationGeneration, "operation_id": e.OperationID,
		"input_author": author}
	if e.AcceptedAt != nil && !e.AcceptedAt.IsZero() {
		out["at"] = e.AcceptedAt.UTC().Format(time.RFC3339)
	} else if !e.CreatedAt.IsZero() {
		out["at"] = e.CreatedAt.UTC().Format(time.RFC3339)
	}
	if len(e.InboxItems) > 0 {
		author = AuthorUnknown // each item's blocks name their own; the lines between are the host's
	}
	if e.WorkingTurns != nil {
		out["turn_data"] = r.turns(e.WorkingTurns.Turns, author)
	} else {
		out["user_data"] = r.data(e.Input, author)
		out["assistant_data"] = r.data(derefContent(e.Response), AuthorAssistant)
	}
	return out
}

// InputAuthor names who sent an accepted input, from its host provenance.
func InputAuthor(p *seam.TranscriptProvenance) string {
	switch {
	case p == nil:
		return AuthorUnknown
	case p.Kind == seam.TranscriptSourceHuman:
		return AuthorOperator
	case p.Kind == seam.TranscriptSourceHeartbeat:
		return "heartbeat"
	case p.ProducerKind != "":
		return "automated:" + p.ProducerKind
	}
	return "automated"
}

// turns marks each block of a working row: assistant rows are the
// assistant's; in user rows the accepted input (sequence 0) is inputAuthor's,
// tool results are tool_result, inbox deliveries are their origin's, and any
// other block is unknown.
func (r attributedRenderer) turns(ts []seam.WorkingTurn, inputAuthor string) any {
	rows := make([]any, 0, len(ts))
	for _, t := range ts {
		author := AuthorUnknown
		if t.Role == seam.WorkingTurnAssistant {
			author = AuthorAssistant
		} else if t.Sequence == 0 {
			author = inputAuthor
		}
		rows = append(rows, map[string]any{"sequence": t.Sequence, "role": t.Role, "quoted_data": r.data(t.Content, author)})
	}
	return rows
}

// blockAuthor names who wrote a block, from the block itself, else rest.
func blockAuthor(b seam.ContentBlock, rest string) string {
	switch {
	case rest == AuthorAssistant:
		return rest
	case b.Type == seam.ContentBlockToolResult:
		return AuthorToolResult
	case b.InboxOrigin == seam.InboxOriginOperator:
		return AuthorOperator
	case b.InboxOrigin != "":
		return "inbox:" + string(b.InboxOrigin)
	}
	return rest
}

func (r attributedRenderer) data(c seam.Content, rest string) []map[string]string {
	out := make([]map[string]string, 0, len(c.Blocks))
	for _, b := range c.Blocks {
		if r.once {
			b = resultOnce(b)
		}
		if row := textData(seam.Content{Blocks: []seam.ContentBlock{b}}); len(row) == 1 {
			row[0]["author"] = blockAuthor(b, rest)
			out = append(out, row[0])
		}
	}
	return out
}
