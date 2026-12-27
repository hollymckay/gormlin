package webfetch

import (
	"context"

	"testing"
	"time"
)

func shortLoadWait(t *testing.T) {
	t.Helper()
	interval, after := loadProbeInterval, interactiveAfter
	loadProbeInterval, interactiveAfter = 5*time.Millisecond, 30*time.Millisecond
	t.Cleanup(func() { loadProbeInterval, interactiveAfter = interval, after })
}

// gormlin_bugs:667: a page that shows text but never leaves readyState loading
// is read once the wait for text is over, not refused for that readyState.
func TestFetchReadsAPageThatStaysLoading(t *testing.T) {
	shortLoadWait(t)
	limit := noTextLimit
	noTextLimit = 60 * time.Millisecond
	t.Cleanup(func() { noTextLimit = limit })
	s := &fakeSession{events: make(chan Event), page: Page{URL: "https://news.example/story", Text: "The article text is here.", DocumentReadyState: "loading"}}
	out, f := run(context.Background(), s, "", "fetch-test", s.page.URL)
	if f != nil || !out.unfinished || out.extract.Text != s.page.Text {
		t.Fatalf("failure %v, unfinished %v, text %q", f, out.unfinished, out.extract.Text)
	}
}

// What this shows (gormlin_bugs:362): a page whose load event never fires,
// but whose document is interactive with text, is read instead of hanging
// until someone stops the call. A page that has not committed a document
// still waits, and Stop still ends it with the cancellation it always had.
func TestFetchReadsAReadablePageWithoutItsLoadEvent(t *testing.T) {
	shortLoadWait(t)
	s := &fakeSession{events: make(chan Event), page: Page{URL: "https://news.example/story", Title: "Story",
		Text: "The article text is here.", DocumentReadyState: "interactive"}}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	out, f := run(ctx, s, "", "fetch-test", s.page.URL)
	if f != nil {
		t.Fatalf("readable page without a load event: %s", f.Error())
	}
	if !out.interactive || out.loads != 0 || out.extract.Text != "The article text is here." {
		t.Fatalf("outcome = interactive %v, loads %d, text %q", out.interactive, out.loads, out.extract.Text)
	}
	if time.Duration(out.loadMS)*time.Millisecond < interactiveAfter {
		t.Fatalf("read after %d ms, before the %s a load event is given", out.loadMS, interactiveAfter)
	}

	blank := &fakeSession{events: make(chan Event), page: Page{URL: "about:blank", DocumentReadyState: "complete"}}
	stopped, stop := context.WithCancel(context.Background())
	time.AfterFunc(100*time.Millisecond, stop)
	if _, f = run(stopped, blank, "", "fetch-test", "https://news.example/other"); f == nil || f.code != "ERR-WEB-FETCH-CANCELLED" {
		t.Fatalf("uncommitted page: failure %v, want ERR-WEB-FETCH-CANCELLED after Stop", f)
	}
}
