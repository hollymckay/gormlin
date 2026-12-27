package main

// headless_surface.go -- one agent run's invisible browser. Spawned children
// and DAG workers browse here, never in the operator's visible browser (DESIGN
// section 5.2 visible-profile authority). It is a windowless CEF browser with
// its own in-memory request context, so it shares no cookies, logins, cache or
// tabs with the operator and owns no window, focus or cursor. It is driven by
// native CEF input and read through the same renderer read bridge as the
// visible browser; no product action uses CDP, and none is involved here.

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/jeffpierce/gormlin/internal/browser/capture"
	"github.com/jeffpierce/gormlin/internal/browser/cef"
	"github.com/jeffpierce/gormlin/internal/browser/dom"
	"github.com/jeffpierce/gormlin/internal/browser/readsnap"
	"github.com/jeffpierce/gormlin/internal/browser/wheel"
	"github.com/jeffpierce/gormlin/internal/seam"
	"github.com/jeffpierce/gormlin/internal/tools"
	browsertools "github.com/jeffpierce/gormlin/internal/tools/browser"
)

type headlessSurface struct {
	siteBlocks    browserSiteBlocks
	fields        sync.RWMutex // A read with an older origin set must settle before sending a fill.
	origins       dom.FilledOrigins
	eval, bundled dom.NativeEvaluator
	session       *cef.AgentSession
	log           *slog.Logger
	operation     seam.OpaqueID
	targetID      string
	readSnaps     *readsnap.Store // read snapshots this page invalidates (browser_readsnap.go)

	navMu        sync.Mutex // serializes optimistic loading and refusal rollback
	mu           sync.Mutex
	loading      bool
	navigation   uint64
	revision     uint64 // every observed native event
	document     uint64 // completed main-frame loads
	httpStatus   int
	lastEvent    string
	rendererGone *int // termination status once the renderer died
	popups       uint64
	changed      chan struct{}
	retired      chan struct{} // actual event-pump return, not browser close request
}

func newHeadlessSurface(session *cef.AgentSession, operation seam.OpaqueID, log *slog.Logger, snaps *readsnap.Store) *headlessSurface {
	s := &headlessSurface{session: session, eval: session.Eval, bundled: session.EvalBundled, log: log, operation: operation, loading: true, readSnaps: snaps, origins: dom.FilledOrigins{Watched: true},
		targetID: fmt.Sprintf("headless:%d", session.Handle()), changed: make(chan struct{}), retired: make(chan struct{})}
	go s.pump()
	return s
}

// pump folds the browser's load, refusal and renderer events into the state the
// navigation receipt and the liveness check read. It ends when the browser is
// destroyed.
func (s *headlessSurface) pump() {
	defer close(s.retired)
	for ev := range s.session.Events() {
		s.mu.Lock()
		s.revision++
		s.lastEvent = ev.Kind.String()
		switch ev.Kind {
		case cef.EventFetchPopup:
			s.popups++
		case cef.EventFetchLoadEnd:
			s.loading, s.httpStatus = false, ev.FetchAux
			s.document++
		case cef.EventFetchLoadError:
			s.loading, s.httpStatus = false, 0
			s.document++
		case cef.EventFetchRenderGone:
			status := ev.FetchAux
			s.rendererGone, s.loading = &status, false
		}
		close(s.changed)
		s.changed = make(chan struct{})
		s.mu.Unlock()
		s.invalidateReadSnapshots(ev.Kind)
		switch ev.Kind {
		case cef.EventFetchDownload, cef.EventFetchPopup:
			s.log.Info("headless browser refused page request", "module", "browser", "receipt", true,
				"operation_id", s.operation, "handle", s.session.Handle(), "kind", ev.Kind.String(),
				"cause", "headless browsers block popups and downloads")
		case cef.EventFetchLoadError:
			s.log.Info("headless browser load failed", "module", "browser", "operation_id", s.operation,
				"handle", s.session.Handle(), "net_error_code", ev.FetchAux)
		case cef.EventFetchRenderGone:
			s.log.Warn("headless browser renderer gone", "effect", "agent_browser_page_lost", "cause", "renderer_process_terminated", "module", "browser", "receipt", true,
				"operation_id", s.operation, "handle", s.session.Handle(), "termination_status", ev.FetchAux)
		}
		if ev.Kind == cef.EventFetchClosed {
			return
		}
	}
}

func (s *headlessSurface) takePopups() uint64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := s.popups
	s.popups = 0
	return n
}

// alive refuses work on a browser whose renderer died; the lease stays until the
// run ends, so the agent gets the cause rather than a silent blank page.
func (s *headlessSurface) alive() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.rendererGone != nil {
		return fmt.Errorf("headless browser renderer terminated (status %d); it cannot be reused in this run", *s.rendererGone)
	}
	return nil
}

func (s *headlessSurface) observation() seam.BrowserObservation {
	s.mu.Lock()
	defer s.mu.Unlock()
	return seam.BrowserObservation{Revision: s.revision, DocumentRevision: s.document,
		NativeBrowserID: int(s.session.Handle()), NativeEvent: s.lastEvent, HTTPStatus: s.httpStatus,
		Loading: s.loading, ObservedAt: time.Now().UTC()}
}

func (s *headlessSurface) Navigate(ctx context.Context, url string) error {
	return s.dispatchLoading(func() error { return s.session.Navigate(ctx, url) })
}

func (s *headlessSurface) Back(ctx context.Context) error {
	return s.dispatchLoading(func() error { return s.session.Back(ctx) })
}

func (s *headlessSurface) Forward(ctx context.Context) error {
	return s.dispatchLoading(func() error { return s.session.Forward(ctx) })
}

func (s *headlessSurface) Reload(ctx context.Context) error {
	return s.dispatchLoading(func() error { return s.session.Reload(ctx) })
}

func (s *headlessSurface) dispatchLoading(dispatch func() error) error {
	s.navMu.Lock()
	defer s.navMu.Unlock()
	s.mu.Lock()
	prior, revision := s.loading, s.revision
	s.navigation++
	command := s.navigation
	s.loading = true
	s.mu.Unlock()
	err := dispatch()
	if err != nil {
		s.mu.Lock()
		if s.navigation == command && s.revision == revision {
			s.loading = prior
			close(s.changed)
			s.changed = make(chan struct{})
		}
		s.mu.Unlock()
	}
	return err
}

func (s *headlessSurface) MouseMove(ctx context.Context, x, y float64) error {
	return s.session.MouseMove(ctx, int32(x), int32(y))
}

func (s *headlessSurface) MouseClick(ctx context.Context, x, y float64) error {
	return s.session.Click(ctx, int32(x), int32(y))
}

func (s *headlessSurface) MouseWheel(ctx context.Context, x, y, dx, dy float64) error {
	return s.session.Wheel(ctx, int32(x), int32(y), int32(dx), int32(dy))
}

func (s *headlessSurface) ResolvePixelWheel(ctx context.Context, dx, dy int32) (wheel.Resolution, error) {
	if err := ctx.Err(); err != nil {
		return wheel.Resolution{}, err
	}
	return wheel.Resolve(dx, dy)
}

func (s *headlessSurface) Capture(ctx context.Context) (capture.Result, error) {
	if err := s.alive(); err != nil {
		return capture.Result{}, err
	}
	return s.session.Capture(ctx)
}

// Events is unused: the family reads page state through the DOM port and
// navigation state through Navigation, never from this stream.
func (s *headlessSurface) Events() <-chan browsertools.HostEvent { return nil }

// HWND is zero: a headless browser has no window.
func (s *headlessSurface) HWND() uintptr { return 0 }

// Eval is retained for the BrowserHost port; measurement only.
func (s *headlessSurface) Eval(ctx context.Context, expression string) (string, error) {
	value, _, err := s.nativeRead(ctx, nil,
		`(function(){var value=(`+expression+`);return value==null?"":String(value);})()`)
	return value, err
}

// nativeRead evaluates expression through the renderer read bridge and logs
// the settled read like the visible browser's.
func (s *headlessSurface) nativeRead(ctx context.Context, expected *seam.BrowserReadContext, expression string) (string, seam.BrowserReadContext, error) {
	if err := s.alive(); err != nil {
		return "", seam.BrowserReadContext{}, err
	}
	started := time.Now()
	value, read, err := s.eval(ctx, expected, expression)
	provenance := tools.ExecutionContextFrom(ctx)
	outcome := "observed"
	if err != nil {
		outcome = "read_failed"
		var nativeError *cef.ReadError
		if errors.As(err, &nativeError) {
			outcome = nativeError.Code
		}
	}
	s.log.Log(ctx, nativeReadLogLevel(ctx, err), "headless browser native read settled", "module", "browser", "receipt", true,
		"operation_id", provenance.OperationID, "tool_call_id", provenance.ToolCallID,
		"config_revision", provenance.ConfigRevision, "handle", s.session.Handle(),
		"expected_context", expected != nil, "outcome", outcome, "browser_id", read.BrowserID,
		"frame_id", read.FrameID, "renderer_id", read.RendererID, "context_id", read.ContextID,
		"result_bytes", len(value), "elapsed_ms", time.Since(started).Milliseconds())
	if err != nil {
		return "", seam.BrowserReadContext{}, err
	}
	return value, read, nil
}
