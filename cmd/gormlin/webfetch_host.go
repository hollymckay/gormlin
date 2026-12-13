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
	"github.com/jeffpierce/gormlin/internal/tools/webfetch"
)

type cefFetchOpener struct {
	host   *cef.Host
	log    *slog.Logger
	wiring *browserWiring
}

func (o cefFetchOpener) Open(ctx context.Context, url, language string) (webfetch.Session, error) {
	session, err := o.host.OpenFetchBrowser(ctx, url, language)
	if err != nil {
		return nil, err
	}
	s := &cefFetchSession{session: session, out: make(chan webfetch.Event, 16), done: make(chan struct{}), retired: make(chan struct{}), log: o.log}
	finish := o.wiring.fetchPumps.start()
	go func() { defer finish(); s.pump() }()
	return s, nil
}

type cefFetchSession struct {
	session *cef.FetchSession
	out     chan webfetch.Event
	done    chan struct{}
	retired chan struct{}
	stop    sync.Once
	log     *slog.Logger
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
		case <-s.done:
			return
		}
	}
}

func (s *cefFetchSession) Events() <-chan webfetch.Event { return s.out }

func (s *cefFetchSession) Read(ctx context.Context) (webfetch.Page, error) {
	page, err := dom.NativeReadPage(ctx, s.session.Eval, "text", nil)
	if err != nil {
		return webfetch.Page{}, err
	}
	out := webfetch.Page{URL: page.URL, Title: page.Title, Text: page.Text,
		Truncated: page.Truncated, TruncationReasons: page.TruncationReasons, DocumentReadyState: page.DocumentReadyState}
	s.readDocumentMeta(ctx, &out)
	return out, nil
}

// Extract walks the rendered page once and pulls its whole text over the read
// bridge in chunks; dom.NativeExtract logs its outcome and typed refusals, so
// the per-chunk bridge receipts are quiet (DEBUG) unless a step fails.
func (s *cefFetchSession) Extract(ctx context.Context, selector string) (dom.Extraction, error) {
	return dom.NativeExtract(quietNativeReads(ctx), s.session.Eval, dom.ExtractRequest{Kind: dom.ExtractKindText, Selector: selector}, nil)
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
