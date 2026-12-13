package webfetch

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/jeffpierce/gormlin/internal/browser/readsnap"
	"github.com/jeffpierce/gormlin/internal/tools"
)

func parseArgs(t *testing.T, args map[string]any) (request, *failure) {
	t.Helper()
	raw, err := json.Marshal(args)
	if err != nil {
		t.Fatal(err)
	}
	return parseRequest(raw)
}

// The language argument is an Accept-Language value: it is kept verbatim,
// capped at its declared length, and anything that could break the request
// header is refused with the tool's typed argument refusal.
func TestParseRequestLanguage(t *testing.T) {
	r, f := parseArgs(t, map[string]any{"url": "https://example.com/", "language": " ja-JP,ja;q=0.9 "})
	if f != nil || r.Language != "ja-JP,ja;q=0.9" {
		t.Fatalf("language not parsed: %+v failure=%+v", r, f)
	}
	refused := []string{"", "ja-JP\r\nX-Evil: 1", "ja_JP", "*", `ja"`, "ja/JP", strings.Repeat("a", maxLanguageLen+1)}
	for _, value := range refused {
		_, f := parseArgs(t, map[string]any{"url": "https://example.com/", "language": value})
		if f == nil || f.code != codeArgs || !strings.Contains(f.message, "language") {
			t.Errorf("language %q was not refused as an argument: %+v", value, f)
		}
	}
	// 256 characters is the declared maximum and is accepted.
	r, f = parseArgs(t, map[string]any{"url": "https://example.com/", "language": strings.Repeat("a", maxLanguageLen)})
	if f != nil || len(r.Language) != maxLanguageLen {
		t.Fatalf("maximum language refused: %+v failure=%+v", r, f)
	}
}

// A cursor page loads nothing, so language has no meaning there and is
// refused with the same argument refusal as url, selector and from_end.
func TestParseRequestRefusesLanguageWithCursor(t *testing.T) {
	_, f := parseArgs(t, map[string]any{"cursor": "next-cursor", "language": "ja-JP"})
	if f == nil || f.code != codeArgs || !strings.Contains(f.message, "language") {
		t.Fatalf("cursor with language not refused: %+v", f)
	}
}

type recordingOpener struct {
	language string
	opens    int
	session  *fakeSession
}

func (o *recordingOpener) Open(_ context.Context, _, language string) (Session, error) {
	o.opens++
	o.language = language
	return o.session, nil
}

// The language reaches the opener and the fetch result names it, capped in the
// receipt while the opener gets the whole value.
func TestFetchPassesLanguageToOpenerAndReceipt(t *testing.T) {
	s := &fakeSession{events: make(chan Event, 2), page: Page{URL: "https://example.com/", Title: "T", Text: "hello", DocumentReadyState: "complete"}}
	s.events <- Event{Kind: EventLoadEnd, Aux: 200}
	o := &recordingOpener{session: s}
	h := handler(o, newGate(), nil, readsnap.New(readsnap.Options{}))
	args, _ := json.Marshal(map[string]any{"url": "https://example.com/", "language": "ja-JP,ja;q=0.9"})
	res, err := h(context.Background(), tools.ToolCall{ID: "lang", Name: ToolName, Arguments: args})
	if err != nil || res.IsError {
		t.Fatalf("err=%v result=%+v", err, res)
	}
	if o.language != "ja-JP,ja;q=0.9" {
		t.Errorf("opener got language %q", o.language)
	}
	if !strings.Contains(res.Content, "language=ja-JP,ja;q=0.9") {
		t.Errorf("result does not name the language:\n%s", res.Content)
	}
}
