package contextplan

import (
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
	for name, c := range map[string]struct {
		items         []seam.InboxItem
		origin        *seam.AcceptedOrigin
		want, authors string
	}{
		"typed":            {nil, nil, "text", "operator"},
		"typed, queued":    {[]seam.InboxItem{typed}, nil, "fix it", "operator"},
		"job and typed":    {[]seam.InboxItem{item("i1", "job", "job j", "done"), typed}, nil, "Message from job j (inbox item i1):\ndone\n\nMessage from the operator (inbox item i2):\nfix it", "inbox:job inbox:job operator operator"},
		"goal":             {[]seam.InboxItem{item("i1", "goal", "g", "go on")}, nil, "Message from goal g (inbox item i1):\ngo on", "inbox:goal inbox:goal"},
		"Jobs brief":       {nil, work(seam.DAGRunWorkProducerKind), "Message from Jobs run r1:\ntext", "automated:dag.run automated:dag.run"},
		"subagent brief":   {nil, work(seam.MessageWorkProducerKind), "Message from agent:a, the agent that started this conversation:\ntext", "automated:message.dispatch automated:message.dispatch"},
		"after compaction": {nil, &seam.AcceptedOrigin{InboxOperator: &automated}, "Message from Host:\ntext", "automated automated"},
	} {
		req := seam.DispatchRequest{Command: seam.SendCommand{Input: seam.TextContent("text"), InboxBatch: c.items, Origin: c.origin}}
		req.History.Entries = []seam.TranscriptEntry{{Input: req.Command.Input, InboxItems: c.items, Provenance: seam.ProvenanceOf(c.origin)}}
		out, err := Project(req, nil)
		if err != nil {
			t.Fatal(err)
		}
		entry := out.History.Entries[0]
		author := inboxBlockAuthors(entry.InboxItems, InputAuthor(entry.Provenance))
		var now, later string
		var authors []string
		for _, b := range out.Command.Input.Blocks {
			now += b.Text
		}
		for i, b := range entry.Input.Blocks {
			later += b.Text
			authors = append(authors, author(i))
		}
		if got := strings.Join(authors, " "); now != c.want || later != c.want || got != c.authors {
			t.Errorf("%s:\n now %q\nthen %q\nwant %q\nauthors %q, want %q", name, now, later, c.want, got, c.authors)
		}
	}
}
