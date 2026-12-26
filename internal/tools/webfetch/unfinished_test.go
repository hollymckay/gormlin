package webfetch

import (
	"context"
	"regexp"
	"strings"
	"testing"

	"github.com/jeffpierce/gormlin/internal/browser/readsnap"
	"github.com/jeffpierce/gormlin/internal/tools"
)

const unfinishedWords = "had not finished loading"

// gormlin_bugs:667: a page read before its load event reached the model as a
// plain success with http_status=0.
func TestFetchSaysThePageHadNotFinishedLoading(t *testing.T) {
	shortLoadWait(t)
	s := &fakeSession{events: make(chan Event), page: Page{URL: "https://news.example/story", Text: strings.Repeat("word ", 500), DocumentReadyState: "interactive"}}
	h := handler(fakeOpener{s}, newGate(), nil, readsnap.New(readsnap.Options{}))
	first, err := h(context.Background(), tools.ToolCall{ID: "t1", Arguments: []byte(`{"url":"https://news.example/story","limit":1000}`)})
	if err != nil || first.IsError {
		t.Fatalf("err=%v result=%+v", err, first)
	}
	if !strings.Contains(first.Content, "http_status=unknown ") {
		t.Errorf("result does not say the status is unknown:\n%.400s", first.Content)
	}
	cursor := regexp.MustCompile(`next_cursor: (\S+)`).FindStringSubmatch(first.Content)
	if cursor == nil {
		t.Fatalf("no second page: %.400s", first.Content)
	}
	second, err := h(context.Background(), tools.ToolCall{ID: "t2", Arguments: []byte(`{"cursor":"` + cursor[1] + `"}`)})
	if err != nil || second.IsError {
		t.Fatalf("err=%v result=%+v", err, second)
	}
	for page, result := range []tools.ToolResult{first, second} {
		facts, _, _ := strings.Cut(result.Content, "BEGIN UNTRUSTED CONTENT")
		if strings.Count(facts, unfinishedWords) != 1 {
			t.Errorf("page %d does not say once that loading had not finished:\n%s", page+1, facts)
		}
	}
}
