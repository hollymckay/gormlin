package webfetch

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/jeffpierce/gormlin/internal/browser/dom"
	"github.com/jeffpierce/gormlin/internal/browser/readsnap"
	"github.com/jeffpierce/gormlin/internal/tools"
)

type fakeSession struct {
	events chan Event
	page   Page
	closed bool
}

func (f *fakeSession) Extract(_ context.Context, selector string) (dom.Extraction, error) {
	return dom.Extraction{URL: f.page.URL, Title: f.page.Title, Text: f.page.Text, Selector: selector}, nil
}

func (f *fakeSession) Events() <-chan Event               { return f.events }
func (f *fakeSession) Read(context.Context) (Page, error) { return f.page, nil }
func (f *fakeSession) Close(context.Context) error        { f.closed = true; return nil }

type fakeOpener struct{ session *fakeSession }

func (o fakeOpener) Open(context.Context, string, string) (Session, error) { return o.session, nil }

func call(url string) tools.ToolCall {
	args, _ := json.Marshal(map[string]string{"url": url})
	return tools.ToolCall{ID: "t1", Name: ToolName, Arguments: args}
}

func TestFetchFramesPageAndCloses(t *testing.T) {
	s := &fakeSession{events: make(chan Event, 4), page: Page{URL: "https://example.com/final", Title: "T", Text: "hello", DocumentReadyState: "complete", Truncated: true, TruncationReasons: []string{"text_char_limit"}}}
	s.events <- Event{Kind: EventPopup}
	s.events <- Event{Kind: EventLoadEnd, Aux: 200}
	res, err := handler(fakeOpener{s}, newGate(), nil, readsnap.New(readsnap.Options{}))(context.Background(), call("https://example.com/a?secret=1"))
	if err != nil || res.IsError {
		t.Fatalf("err=%v result=%+v", err, res)
	}
	for _, want := range []string{"http_status=200", "total_chars=5", "last_page: true", "popups_refused=1", "BEGIN UNTRUSTED CONTENT", "URL: https://example.com/final", "hello"} {
		if !strings.Contains(res.Content, want) {
			t.Errorf("result missing %q:\n%s", want, res.Content)
		}
	}
	if !s.closed {
		t.Error("browser was not closed")
	}
}

func TestFetchRefusalsNameTheirCause(t *testing.T) {
	cases := map[string]Event{"ERR-WEB-FETCH-LOAD": {Kind: EventLoadError, Aux: -105}, "ERR-WEB-FETCH-DOWNLOAD": {Kind: EventDownload}}
	for code, ev := range cases {
		s := &fakeSession{events: make(chan Event, 1)}
		s.events <- ev
		res, _ := handler(fakeOpener{s}, newGate(), nil, readsnap.New(readsnap.Options{}))(context.Background(), call("http://example.com"))
		if !res.IsError || !strings.Contains(res.Content, code) || !s.closed {
			t.Errorf("%s: closed=%v result=%+v", code, s.closed, res)
		}
	}
	res, _ := handler(fakeOpener{}, newGate(), nil, readsnap.New(readsnap.Options{}))(context.Background(), call("file:///etc/passwd"))
	if !res.IsError || !strings.Contains(res.Content, "bad scheme") {
		t.Errorf("scheme refusal: %+v", res)
	}
}

func TestGateRefusesPastQueueDepthAndSpacesStarts(t *testing.T) {
	g := newGate()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	began := time.Now()
	for i := 0; i < maxConcurrent; i++ {
		release, _, _, err := g.acquire(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer release()
	}
	if elapsed := time.Since(began); elapsed < startInterval {
		t.Errorf("%d starts took %v, want at least %v", maxConcurrent, elapsed, startInterval)
	}
	short, stop := context.WithCancel(ctx)
	for i := 0; i < maxQueued; i++ {
		go g.acquire(short)
	}
	time.Sleep(100 * time.Millisecond)
	if _, _, depth, err := g.acquire(ctx); err != errQueueFull || depth != maxQueued {
		t.Errorf("err=%v depth=%d, want queue full at %d", err, depth, maxQueued)
	}
	stop()
}

func TestFetchPDFIsTypedNotSilentlyEmpty(t *testing.T) {
	s := &fakeSession{events: make(chan Event, 2), page: Page{URL: "https://example.com/a.pdf", ContentType: "application/pdf", DocumentReadyState: "complete", BodyBytes: 4096}}
	s.events <- Event{Kind: EventLoadEnd, Aux: 200}
	res, _ := handler(fakeOpener{s}, newGate(), nil, readsnap.New(readsnap.Options{}))(context.Background(), call("https://example.com/a.pdf"))
	for _, want := range []string{codePDFNotRead, "is a PDF", "4096 bytes", "text was not extracted"} {
		if !res.IsError || !strings.Contains(res.Content, want) {
			t.Errorf("pdf result missing %q: %+v", want, res)
		}
	}
}

func TestFetchEmptyNonPDFPageSaysSo(t *testing.T) {
	s := &fakeSession{events: make(chan Event, 2), page: Page{URL: "https://example.com/", ContentType: "text/html; charset=utf-8", DocumentReadyState: "complete"}}
	s.events <- Event{Kind: EventLoadEnd, Aux: 200}
	res, _ := handler(fakeOpener{s}, newGate(), nil, readsnap.New(readsnap.Options{}))(context.Background(), call("https://example.com/"))
	for _, want := range []string{"total_chars=0", "document_ready_state=complete", "title_present=false", "content_type=text/html"} {
		if res.IsError || !strings.Contains(res.Content, want) {
			t.Errorf("empty-page result missing %q: %+v", want, res)
		}
	}
}
