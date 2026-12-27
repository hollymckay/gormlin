package webfetch

import (
	"context"
	"log/slog"
	"net/url"
	"strings"
	"time"
)

// Declared bounds of the load wait. Only noTextLimit ends the call, for a page that still shows
// no text. They decide when a page that is readable but whose load event has not fired is read
// anyway, and how often a long wait says where it is.
var (
	loadProbeInterval = time.Second      // how often a waiting load is probed
	loadProbeRead     = 2 * time.Second  // one probe's read bound
	interactiveAfter  = 8 * time.Second  // a readable page is read from here on without its load event
	loadProgressEvery = 10 * time.Second // a waiting load logs where it is
	noTextLimit       = 30 * time.Second // a page still showing no text is given up here
)

// loadWait is the first stage of a fetch: it ends at the main frame's load
// event, as before, or, once interactiveAfter has passed, at a probe that
// finds the document interactive with text, the way a person reads a page
// whose ads or trackers never finish. On 2026-12-08 two fetches (theverge.com,
// topclassactions.com) sat 55 s on "loading the page" with no line logged
// until Jeff stopped them (gormlin_bugs:362).
type loadWait struct {
	began       time.Time
	lastLog     time.Time
	interactive bool   // ended by a readable document, not the load event
	readyState  string // what the last probe saw
	probeErr    string
}

// probe reads the page once and says whether it can be read now.
func (w *loadWait) probe(ctx context.Context, s Session) bool {
	readCtx, cancel := context.WithTimeout(ctx, loadProbeRead)
	page, err := s.Read(readCtx)
	cancel()
	if err != nil {
		w.probeErr = err.Error()
		return false
	}
	w.probeErr, w.readyState = "", page.DocumentReadyState
	// From noTextLimit on, any real document that shows text is read, whatever its readyState.
	late := time.Since(w.began) >= noTextLimit && page.URL != "" && !strings.HasPrefix(page.URL, "about:") && strings.TrimSpace(page.Text) != ""
	if time.Since(w.began) < interactiveAfter || !(late || readableDocument(page)) {
		return false
	}
	w.interactive = true
	return true
}

// readableDocument: the navigation has committed a real document that is at
// least interactive and already shows text.
func readableDocument(page Page) bool {
	if page.URL == "" || strings.HasPrefix(page.URL, "about:") {
		return false
	}
	ready := page.DocumentReadyState == "interactive" || page.DocumentReadyState == "complete"
	return ready && strings.TrimSpace(page.Text) != ""
}

// progress logs a long wait at most once per loadProgressEvery.
func (w *loadWait) progress(ctx context.Context, fetchID, target string) {
	if time.Since(w.lastLog) < loadProgressEvery {
		return
	}
	w.lastLog = time.Now()
	host := ""
	if u, err := url.Parse(target); err == nil {
		host = u.Hostname()
	}
	slog.InfoContext(ctx, "web_fetch still loading", "module", module, "fetch_id", fetchID, "host", host,
		"elapsed_ms", time.Since(w.began).Milliseconds(), "ready_state", w.readyState, "probe_error", w.probeErr,
		"effect", "the page has not fired its load event; it is read once it is interactive with text")
}
