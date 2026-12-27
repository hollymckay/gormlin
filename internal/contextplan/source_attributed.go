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
			turns: func(ts []seam.WorkingTurn) any { return renderer.turns(ts, AuthorUnknown, nil) }}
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
	if e.WorkingTurns != nil {
		out["turn_data"] = r.turns(e.WorkingTurns.Turns, author, e.InboxItems)
	} else {
		out["user_data"] = r.data(e.Input, inboxBlockAuthors(e.InboxItems, author))
		out["assistant_data"] = r.data(derefContent(e.Response), func(int) string { return AuthorAssistant })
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
func (r attributedRenderer) turns(ts []seam.WorkingTurn, inputAuthor string, items []seam.InboxItem) any {
	rows := make([]any, 0, len(ts))
	for _, t := range ts {
		author := func(int) string { return AuthorAssistant }
		if t.Role != seam.WorkingTurnAssistant {
			author = userBlockAuthor(t, inputAuthor)
			if t.Sequence == 0 && len(items) > 0 {
				itemAuthor := inboxBlockAuthors(items, inputAuthor)
				author = func(i int) string {
					if t.Content.Blocks[i].Type == seam.ContentBlockToolResult {
						return AuthorToolResult
					}
					return itemAuthor(i)
				}
			}
		}
		rows = append(rows, map[string]any{"sequence": t.Sequence, "role": t.Role, "quoted_data": r.data(t.Content, author)})
	}
	return rows
}

// inboxBlockAuthors follows InboxContent's layout, including its host-only
// digest and combined image notice. Those host blocks are not operator text.
func inboxBlockAuthors(items []seam.InboxItem, fallback string) func(int) string {
	var authors []string
	if _, ok := seam.ChildResultDigest(items); ok {
		authors = append(authors, AuthorUnknown)
	}
	imagePending, imageAdded := false, false
	for _, item := range items {
		if item.IsHostImageNote() {
			imagePending = true
			continue
		}
		if imagePending && !imageAdded {
			authors = append(authors, AuthorUnknown)
			imageAdded = true
		}
		author := fallback
		if item.Origin != "" {
			author = originAuthor(item.Origin)
		}
		if item.AgentMessage != nil || item.Origin != seam.InboxOriginOperator || item.SourceRef != "" || len(items) > 1 {
			authors = append(authors, author)
		}
		for range item.Content.Blocks {
			authors = append(authors, author)
		}
	}
	if imagePending && !imageAdded {
		authors = append(authors, AuthorUnknown)
	}
	return func(i int) string {
		if i < len(authors) {
			return authors[i]
		}
		return fallback
	}
}

// originAuthor names an inbox delivery's author: the operator, else inbox:<origin>.
func originAuthor(origin seam.InboxOrigin) string {
	if origin == seam.InboxOriginOperator {
		return AuthorOperator
	}
	return "inbox:" + string(origin)
}

func userBlockAuthor(t seam.WorkingTurn, inputAuthor string) func(int) string {
	return func(i int) string {
		if t.Content.Blocks[i].Type == seam.ContentBlockToolResult {
			return AuthorToolResult
		}
		for _, link := range t.ControlLinks {
			if link.InboxBlockCount > 0 && i >= link.InboxBlockStart && i < link.InboxBlockStart+link.InboxBlockCount {
				return originAuthor(link.InboxOrigin)
			}
		}
		if t.Sequence == 0 {
			return inputAuthor
		}
		return AuthorUnknown
	}
}

func (r attributedRenderer) data(c seam.Content, author func(int) string) []map[string]string {
	out := make([]map[string]string, 0, len(c.Blocks))
	for i, b := range c.Blocks {
		if r.once {
			b = resultOnce(b)
		}
		if row := textData(seam.Content{Blocks: []seam.ContentBlock{b}}); len(row) == 1 {
			row[0]["author"] = author(i)
			out = append(out, row[0])
		}
	}
	return out
}
