// Package webfetch is the agent web_fetch tool: it loads one http(s) page in
// a windowless browser that is not the daily-driver browser, waits for load
// plus a bounded settle, extracts the whole rendered text once into a
// host-side snapshot and returns it page by page, by cursor, inside an
// untrusted frame. The browser engine is reached through the Opener port.
package webfetch

import (
	"context"

	"github.com/jeffpierce/gormlin/internal/browser/dom"
)

// EventKind is what a fetch browser reports while it loads.
type EventKind int

const (
	EventLoadEnd    EventKind = iota + 1 // Aux = HTTP status
	EventLoadError                       // Aux = net error code
	EventDownload                        // a download was refused
	EventPopup                           // a popup was refused
	EventRenderGone                      // renderer process died; Aux = termination status
)

// Event is one report from a fetch browser.
type Event struct {
	Kind EventKind
	Aux  int
}

// Page is the rendered page as read by the shared DOM text reader. It is the
// readiness probe (and PDF / empty-page evidence); the text the caller gets
// comes from Session.Extract.
type Page struct {
	URL               string
	Title             string
	Text              string
	Truncated         bool
	TruncationReasons []string

	// Reported by the browser when it can; empty/zero means not reported.
	ContentType        string // document.contentType, e.g. application/pdf
	DocumentReadyState string
	BodyBytes          int64 // decoded size of the main document; 0 = unknown
	// NavigatorLanguage is the page's navigator.languages[0]: the language the
	// browser actually presented, checked against a requested language.
	NavigatorLanguage string
}

// Session is one open fetch browser. Close is always called exactly once.
// Extract is the one whole-page walk (dom.NativeExtract, kind text), scoped to
// the first match of selector when it is not empty; it runs once per fetch,
// after Read has seen the page rendered.
type Session interface {
	Events() <-chan Event
	Read(ctx context.Context) (Page, error)
	Extract(ctx context.Context, selector string) (dom.Extraction, error)
	Close(ctx context.Context) error
}

// Opener starts a fetch browser loading url. language, when not empty, is
// the Accept-Language of that browser's private request context (an
// Accept-Language value such as "ja-JP,ja;q=0.9"); "" leaves the browser
// default unchanged.
type Opener interface {
	Open(ctx context.Context, url, language string) (Session, error)
}
