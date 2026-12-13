package webfetch

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/jeffpierce/gormlin/internal/browser/readsnap"
	"github.com/jeffpierce/gormlin/internal/tools"
)

type countingOpener struct {
	session *fakeSession
	opens   int
}

func (o *countingOpener) Open(context.Context, string, string) (Session, error) {
	o.opens++
	o.session.events <- Event{Kind: EventLoadEnd, Aux: 200}
	return o.session, nil
}

func pageCall(ctx context.Context, t *testing.T, h tools.RichHandler, args map[string]any) pageOut {
	t.Helper()
	raw, _ := json.Marshal(args)
	res, err := h(ctx, tools.ToolCall{ID: "t", Name: ToolName, Arguments: raw})
	if err != nil {
		t.Fatal(err)
	}
	return parseOut(t, res)
}

// The cursor wire: pages served by cursor join to the whole text, never take a
// gate slot or open a browser, and refuse forged, foreign, stale and mixed calls
// with their typed codes.
func TestCursorPagesComeFromTheSnapshotOnly(t *testing.T) {
	text := strings.Repeat("words héllo 😀 ", 4000) // 60,000 UTF-16 units, surrogate pairs throughout
	o := &countingOpener{session: &fakeSession{events: make(chan Event, 4),
		page: Page{URL: "https://example.com/", Title: "T", Text: text, DocumentReadyState: "complete"}}}
	g := newGate()
	clock := &witnessClock{}
	h := handler(o, g, nil, readsnap.New(readsnap.Options{Now: clock.now}))
	a := asAgent("a")
	first := pageCall(a, t, h, map[string]any{"url": "https://example.com/"})
	if first.isErr || first.fields["total_chars"] != itoa(units(text)) || !strings.HasPrefix(first.next, cursorPrefix) || first.prev != "" {
		t.Fatalf("first page: %s", first.raw)
	}
	starts, _, _ := g.counters()
	joined, cur := first.text, first
	for cur.next != "" {
		cur = pageCall(a, t, h, map[string]any{"cursor": cur.next})
		if cur.isErr {
			t.Fatalf("cursor page: %s", cur.raw)
		}
		joined += cur.text
	}
	if after, _, _ := g.counters(); joined != text || !cur.last || after != starts || o.opens != 1 {
		t.Fatalf("joined=%v last=%v gate starts %d->%d opens=%d", joined == text, cur.last, starts, after, o.opens)
	}
	back := pageCall(a, t, h, map[string]any{"cursor": cur.prev, "limit": 1000})
	if back.isErr || back.fields["end"] != cur.fields["position"] || back.fields["page_chars"] != "1000" {
		t.Fatalf("prev page with limit: %s", back.raw)
	}
	refusals := []struct {
		ctx          context.Context
		args         map[string]any
		code, reason string
	}{
		{a, map[string]any{"cursor": first.next[:len(first.next)-2] + "AA"}, codeCursorInvalid, readsnap.InvalidSignature},
		{asAgent("b"), map[string]any{"cursor": first.next}, codeCursorInvalid, readsnap.InvalidWrongOwner},
		{a, map[string]any{"cursor": "rs1.x.y"}, codeCursorInvalid, readsnap.InvalidMalformed},
		{a, map[string]any{"cursor": "wf2.x.y"}, codeCursorInvalid, readsnap.InvalidVersion},
		{a, map[string]any{"cursor": first.next, "url": "https://example.com/"}, codeArgs, ""},
		{a, map[string]any{"cursor": first.next, "selector": "main"}, codeArgs, ""},
		{a, map[string]any{}, codeArgs, ""},
		{a, map[string]any{"url": "https://example.com/", "limit": 10}, codeArgs, ""},
	}
	for i, c := range refusals {
		r := pageCall(c.ctx, t, h, c.args)
		reason, _ := r.err["reason"].(string)
		if !r.isErr || r.err["code"] != c.code || reason != c.reason {
			t.Errorf("refusal %d: %s", i, r.raw)
		}
	}
	clock.add(readsnap.DefaultIdleTTL + time.Second)
	r := pageCall(a, t, h, map[string]any{"cursor": first.next})
	if r.err["code"] != codeCursorStale || r.err["reason"] != string(readsnap.ReasonExpired) {
		t.Fatalf("expired: %s", r.raw)
	}
	if after, _, _ := g.counters(); after != starts || o.opens != 1 {
		t.Fatalf("refusals took a slot or opened a page: starts %d->%d opens=%d", starts, after, o.opens)
	}
}

func TestFromEndServesTheLastPage(t *testing.T) {
	text := strings.Repeat("x", 45000)
	o := &countingOpener{session: &fakeSession{events: make(chan Event, 4), page: Page{URL: "https://e.com/", Text: text, DocumentReadyState: "complete"}}}
	h := handler(o, newGate(), nil, readsnap.New(readsnap.Options{}))
	last := pageCall(context.Background(), t, h, map[string]any{"url": "https://e.com/", "from_end": true})
	if last.isErr || last.fields["position"] != "25000" || last.fields["end"] != "45000" || !last.last || last.prev == "" {
		t.Fatalf("from_end: %s", last.raw)
	}
}

// The schema and description are the model's only guide to paging.
func TestDefinitionDescribesPaging(t *testing.T) {
	def := Definition()
	var schema struct {
		Required   []string                   `json:"required"`
		Properties map[string]json.RawMessage `json:"properties"`
	}
	if err := json.Unmarshal(def.InputSchema, &schema); err != nil {
		t.Fatal(err)
	}
	for _, field := range []string{"url", "cursor", "from_end", "selector", "limit"} {
		if _, ok := schema.Properties[field]; !ok {
			t.Errorf("schema lacks %s", field)
		}
	}
	if len(schema.Required) != 0 || !strings.Contains(string(schema.Properties["limit"]), `"maximum":100000`) {
		t.Errorf("url must not be schema-required (cursor calls omit it); limit bounded: %s", def.InputSchema)
	}
	for _, want := range []string{"whole rendered text", "next_cursor", "prev_cursor", "total_chars", "loads nothing",
		"from_end", "ERR-WEB-FETCH-SELECTOR-NO-MATCH", "ERR-WEB-FETCH-SELECTOR-INVALID", "8 MiB", "ERR-WEB-FETCH-SIZE-LIMIT",
		"ERR-WEB-FETCH-TIME-BUDGET", "10 minutes", "64 MiB", "ERR-WEB-FETCH-CURSOR-STALE", "expired, evicted, or unknown", "ERR-WEB-FETCH-CURSOR-INVALID", "fetch again without a cursor"} {
		if !strings.Contains(def.Description, want) {
			t.Errorf("description lacks %q", want)
		}
	}
	if strings.Contains(def.Description, "up to 20000 characters") {
		t.Error("description still states the old 20000-character cap")
	}
}
