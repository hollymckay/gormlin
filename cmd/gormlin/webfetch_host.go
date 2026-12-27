package main

// webfetch_host.go -- adapts cef.Host's windowless fetch browser to the
// web_fetch tool's Opener port. The tool owns every bound; this file only
// translates browser events, runs the shared DOM text reader as the render
// probe and the one whole-page extraction (dom.NativeExtract).

import (
	"context"
	"errors"
	"log/slog"
	"sync"

	"github.com/jeffpierce/gormlin/internal/browser/cef"
	"github.com/jeffpierce/gormlin/internal/browser/dom"
	"github.com/jeffpierce/gormlin/internal/egress"
	"github.com/jeffpierce/gormlin/internal/tools"
	"github.com/jeffpierce/gormlin/internal/tools/webfetch"
)

type cefFetchOpener struct {
	host   *cef.Host
	log    *slog.Logger
	wiring *browserWiring
	script string // when set, Extract returns this expression's value instead of the page text
}

func (o cefFetchOpener) Open(ctx context.Context, url, language string) (webfetch.Session, error) {
	s := &cefFetchSession{out: make(chan webfetch.Event, 16), done: make(chan struct{}), retired: make(chan struct{}),
		refused: make(chan webfetch.Event, 1), log: o.log, script: o.script}
	session, err := o.host.OpenFetchBrowser(ctx, url, language, func(session *cef.FetchSession) error {
		return o.wiring.guardPrivateBrowser(ctx, session, &siteDriver{tabID: "fetch:" + session.Key().String(),
			agent: browserEgressAgent(ctx), operation: tools.ExecutionContextFrom(ctx).OperationID, done: s.done,
			sink: &browserSiteBlocks{}, onRefused: s.siteRefused, onNewRules: s.rulesArrived})
	})
	if err != nil {
		s.stop.Do(func() { close(s.done) })
		return nil, err
	}
	s.session = session
	finish := o.wiring.fetchPumps.start()
	go func() { defer finish(); s.pump() }()
	return s, nil
}

type cefFetchSession struct {
	session *cef.FetchSession
	out     chan webfetch.Event
	done    chan struct{}
	retired chan struct{}
	refused chan webfetch.Event // the site rules ended the fetch
	stop    sync.Once
	log     *slog.Logger
	script  string
}

// siteRefused hears of every request the site rules stop, on CEF's threads and
// before Chromium does. Only the page itself ends the fetch.
func (s *cefFetchSession) siteRefused(r cef.SiteRequest, err error) {
	if !siteBlockEndsNavigation(string(r.Hop)) {
		return
	}
	event := webfetch.Event{Kind: webfetch.EventSiteRefused, Text: siteBlockMessage(siteURLHost(r.URL), err)}
	var denied *egress.Denied
	if errors.As(err, &denied) {
		event.Aux = 1
	}
	s.refuse(event)
}

func (s *cefFetchSession) refuse(event webfetch.Event) {
	select {
	case s.refused <- event:
	default: // the first refusal is the one that is told
	}
}

func (s *cefFetchSession) rulesArrived() {
	s.refuse(webfetch.Event{Kind: webfetch.EventSiteRefused, Aux: 1,
		Text: "You got your first site rule while this page was loading. Fetch it again to load it under your rules."})
}

// pump translates browser events until the browser is destroyed or Close
// is requested, whichever comes first. Retirement joins actual return.
func (s *cefFetchSession) pump() {
	defer close(s.retired)
	for {
		select {
		case ev := <-s.session.Events():
			var kind webfetch.EventKind
			switch ev.Kind {
			case cef.EventFetchLoadEnd:
				kind = webfetch.EventLoadEnd
			case cef.EventFetchLoadError:
				select {
				case refused := <-s.refused: // the refusal is why it failed
					s.end(refused)
					return
				default:
				}
				kind = webfetch.EventLoadError
			case cef.EventFetchDownload:
				kind = webfetch.EventDownload
			case cef.EventFetchPopup:
				kind = webfetch.EventPopup
			case cef.EventFetchRenderGone:
				kind = webfetch.EventRenderGone
			case cef.EventFetchClosed:
				return
			default:
				continue
			}
			select {
			case s.out <- webfetch.Event{Kind: kind, Aux: ev.FetchAux}:
			default:
				s.log.Warn("web_fetch event dropped", "effect", "fetch_progress_event_lost", "module", "web_fetch", "kind", ev.Kind.String(), "cause", "tool event buffer full")
			}
		case refused := <-s.refused:
			s.end(refused)
			return
		case <-s.done:
			return
		}
	}
}

// end tells the tool the site rules ended the fetch. The tool then closes it.
func (s *cefFetchSession) end(refused webfetch.Event) {
	select {
	case s.out <- refused:
	case <-s.done:
	}
}

func (s *cefFetchSession) Events() <-chan webfetch.Event { return s.out }

func (s *cefFetchSession) Read(ctx context.Context) (webfetch.Page, error) {
	page, err := dom.NativeReadPage(ctx, s.session.Eval, "text", nil)
	if err != nil {
		return webfetch.Page{}, err
	}
	out := webfetch.Page{Context: page.Context, URL: page.URL, Title: page.Title, Text: page.Text,
		Truncated: page.Truncated, TruncationReasons: page.TruncationReasons, DocumentReadyState: page.DocumentReadyState}
	if err := s.readDocumentMeta(ctx, &out); err != nil {
		return webfetch.Page{}, err
	}
	return out, nil
}

// An inferred PDF can be a complete-empty candidate at the render deadline.
// It gets no extraction, so use the same native pin for a value-free check.
func (s *cefFetchSession) Confirm(ctx context.Context, expected cef.ReadContext) error {
	_, _, err := s.session.Eval(ctx, &expected, `"ok"`)
	return err
}

// Extract walks the rendered page once and pulls its whole text over the read
// bridge in chunks; dom.NativeExtract logs its outcome and typed refusals, so
// the per-chunk bridge receipts are quiet (DEBUG) unless a step fails.
func (s *cefFetchSession) Extract(ctx context.Context, selector string, expected cef.ReadContext) (dom.Extraction, error) {
	if s.script != "" {
		pinned := func(ctx context.Context, _ *cef.ReadContext, expression string) (string, cef.ReadContext, error) {
			value, actual, err := s.session.Eval(ctx, &expected, expression)
			// Dispatch refusal (rc 5) returns no context. In-flight invalidation
			// answers with the saved browser/frame (shim_read_origins.h); the
			// script may already have run. Never replay that operation. A native
			// stale_context refusal precedes execution even in the renderer.
			var read *cef.ReadError
			if errors.As(err, &read) && read.Code == "fetch_replacing" && actual.BrowserID != 0 {
				s.log.WarnContext(ctx, "web_fetch script interrupted", "module", "web_fetch", "request_id", read.RequestID,
					"cause", read.Code, "effect", "script may have run; not replayed")
				return "", actual, &cef.ReadError{Code: "fetch_script_interrupted", RequestID: read.RequestID, Cause: read.Code}
			}
			return value, actual, err
		}
		return webfetch.ExtractScript(ctx, pinned, s.script)
	}
	return dom.NativeExtract(quietNativeReads(ctx), s.session.Eval, dom.ExtractRequest{Kind: dom.ExtractKindText, Selector: selector}, &expected)
}

func (s *cefFetchSession) Close(ctx context.Context) error {
	err := s.session.Close(ctx)
	s.stop.Do(func() { close(s.done) })
	select {
	case <-s.retired:
		return err
	case <-ctx.Done():
		return errors.Join(err, ctx.Err()) // application retains the pump join
	}
}
