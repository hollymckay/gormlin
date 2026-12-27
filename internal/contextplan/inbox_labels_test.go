package contextplan

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/jeffpierce/gormlin/internal/seam"
)

// gormlin_bugs:619: the model can tell the operator's words from everyone
// else's, in the current turn and in the history alike.
func TestInputsNameTheirAuthor(t *testing.T) {
	item := func(id seam.OpaqueID, origin seam.InboxOrigin, source, text string) seam.InboxItem {
		return seam.InboxItem{ItemID: id, Origin: origin, SourceRef: source, Content: seam.TextContent(text)}
	}
	work := func(kind string) *seam.AcceptedOrigin {
		return &seam.AcceptedOrigin{Work: &seam.AcceptedWorkOrigin{Producer: seam.WorkProducerIdentity{Kind: kind, ResourceID: "r1", StandingAgentID: "agent:a"}}}
	}
	typed, automated := item("i2", "operator", "", "fix it"), false
	// A child result whose pictures the projection puts in as blocks of their own.
	drew := func(pictures int) seam.InboxItem {
		picture := seam.ContentBlock{Type: seam.ContentBlockImage, URI: "gormlin-objects://sha256/aa/aa/" + strings.Repeat("a", 64), MediaType: "image/png", Size: 1}
		content := seam.Content{Blocks: append(seam.TextContent("drawn").Blocks, slices.Repeat([]seam.ContentBlock{picture}, pictures)...)}
		raw, err := json.Marshal(map[string]any{"schema_version": seam.ChildResultInputSchema, "observation": map[string]any{"response": content}})
		if err != nil {
			t.Fatal(err)
		}
		return item("i1", "job", "child result c", string(raw))
	}
	const drawn = "Message from child result c (inbox item i1):\n" + `{"schema_version":"` + seam.ChildResultInputSchema + `","observation":{"child":{},"parent":{},"source":{},"response":{"blocks":[{"type":"text","text":"drawn"}]}}}` +
		"\n\nMessage from the operator (inbox item i2):\nfix it"
	for name, c := range map[string]struct {
		items         []seam.InboxItem
		origin        *seam.AcceptedOrigin
		want, authors string
	}{
		"typed":            {nil, nil, "text", "operator"},
		"typed, queued":    {[]seam.InboxItem{typed}, nil, "fix it", "operator"},
		"job and typed":    {[]seam.InboxItem{item("i1", "job", "job j", "done"), typed}, nil, "Message from job j (inbox item i1):\ndone\n\nMessage from the operator (inbox item i2):\nfix it", "unknown inbox:job unknown operator"},
		"one picture":      {[]seam.InboxItem{drew(1), typed}, nil, drawn, "unknown inbox:job inbox:job unknown operator"},
		"two pictures":     {[]seam.InboxItem{drew(2), typed}, nil, drawn, "unknown inbox:job inbox:job inbox:job unknown operator"},
		"goal":             {[]seam.InboxItem{item("i1", "goal", "g", "go on")}, nil, "Message from goal g (inbox item i1):\ngo on", "unknown inbox:goal"},
		"Jobs brief":       {nil, work(seam.DAGRunWorkProducerKind), "Message from Jobs run r1:\ntext", "automated:dag.run automated:dag.run"},
		"subagent brief":   {nil, work(seam.MessageWorkProducerKind), "Message from agent:a, the agent that started this conversation:\ntext", "automated:message.dispatch automated:message.dispatch"},
		"after compaction": {nil, &seam.AcceptedOrigin{InboxOperator: &automated}, "Message from Host:\ntext", "automated automated"},
	} {
		req := seam.DispatchRequest{Command: seam.SendCommand{Input: seam.TextContent("text"), InboxBatch: c.items, Origin: c.origin}}
		req.History.Entries = []seam.TranscriptEntry{{Input: req.Command.Input, InboxItems: c.items, Provenance: seam.ProvenanceOf(c.origin)}}
		// The same items at a tool boundary, as PrepareInboxTurn records them.
		boundary := seam.WorkingTurn{Sequence: 1, Role: seam.WorkingTurnUser}
		for _, item := range c.items {
			part := seam.InboxPart([]seam.InboxItem{item}, len(c.items) > 1, len(boundary.Content.Blocks) > 0)
			boundary.Content.Blocks = append(boundary.Content.Blocks, part.Blocks...)
			boundary.ControlLinks = append(boundary.ControlLinks, seam.WorkingTurnControlLink{InboxOrigin: item.Origin,
				InboxBlockStart: len(boundary.Content.Blocks) - len(item.Content.Blocks), InboxBlockCount: len(item.Content.Blocks)})
		}
		if len(c.items) > 0 {
			req.WorkingTurns = &seam.WorkingTurnSequence{Turns: []seam.WorkingTurn{boundary}}
		}
		out, err := Project(req, nil)
		if err != nil {
			t.Fatal(err)
		}
		text := func(content seam.Content) (all string) {
			for _, b := range content.Blocks {
				all += b.Text
			}
			return all
		}
		authors := func(rows any) string {
			var names []string
			for _, row := range rows.([]map[string]string) {
				names = append(names, row["author"])
			}
			return strings.Join(names, " ")
		}
		rows := rowsFor(SourceViewOnce)
		entry := out.History.Entries[0]
		now, later, got := text(out.Command.Input), text(entry.Input), authors(rows.entry(entry).(map[string]any)["user_data"])
		if now != c.want || later != c.want || got != c.authors {
			t.Errorf("%s:\n now %q\nthen %q\nwant %q\nauthors %q, want %q", name, now, later, c.want, got, c.authors)
		}
		if out.WorkingTurns != nil {
			turn := out.WorkingTurns.Turns[0]
			got := authors(rows.turns([]seam.WorkingTurn{turn}).([]any)[0].(map[string]any)["quoted_data"])
			if text(turn.Content) != c.want || got != c.authors {
				t.Errorf("%s, at a tool boundary:\n got %q\nwant %q\nauthors %q, want %q", name, text(turn.Content), c.want, got, c.authors)
			}
		}
	}
}
