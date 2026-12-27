// Gormlin-native; nothing ported.
//
// browser_takeover_frames.go composes the takeover page and its frame stream
// on the takeover listener: GET /takeover serves a credential prompt that
// admits nothing, and the prompt's WebSocket upgrade on /frames carries the
// ticket in its URL and the credential beside a fixed subprotocol, so the listener's
// admit runs once before protocols switch. One viewer then gets the admitted
// page's retained paint as JPEGs: one write in flight and one pending frame,
// which the newest paint replaces.
package main

// browser_takeover_frames.go covers takeover frame delivery.

import (
	"bytes"
	"context"
	"crypto/sha256"
	_ "embed"
	"encoding/base64"
	"errors"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/gorilla/websocket"
	"github.com/jeffpierce/gormlin/internal/browser/cef"
)

const (
	takeoverPagePath   = "/takeover"
	takeoverFramesPath = "/frames"
	// takeoverSubprotocol is the only protocol the upgrade selects; the
	// credential offer beside it is never echoed.
	takeoverSubprotocol      = "gormlin.takeover.v1"
	takeoverCredentialPrefix = "credential."
	// takeoverFrameCadence is the agent browser's windowless_frame_rate of 10
	// (shim_fetch_browser.c#create_windowless); a faster read finds no newer paint.
	takeoverFrameCadence = 100 * time.Millisecond
	// takeoverFrameMaxJPEG bounds one encoded frame; a larger one is dropped.
	takeoverFrameMaxJPEG = 4 << 20
	// takeoverFrameWriteWait bounds the one write in flight; a stalled viewer then ends.
	takeoverFrameWriteWait = 10 * time.Second
	// takeoverHandshakeWait bounds the upgrade response write, so a pending upgrade drains on close.
	takeoverHandshakeWait = 5 * time.Second
	// takeoverInboundMaxBytes bounds viewer messages read only to detect a close.
	takeoverInboundMaxBytes = 1024
	takeoverJPEGQuality     = 80
)

const (
	takeoverUpgradeMalformed = "upgrade_malformed"
	takeoverOfferMalformed   = "credential_offer_malformed"
	takeoverPageUnavailable  = "page_unavailable"
	takeoverListenerClosing  = "listener_closing"
)

//go:embed takeover_page.html
var takeoverPage []byte

// takeoverFrameSource is the admitted page's retained paint; *cef.AgentSession
// and *cef.AgentFrameBench implement it.
type takeoverFrameSource interface {
	NewerFrame(ctx context.Context, after uint64) (cef.AgentFrame, bool, error)
}

// takeoverPageFrames binds the frame reader to the session of a server-owned page.
func takeoverPageFrames(page headlessPage) (takeoverFrameSource, error) {
	surface, ok := page.host.(*headlessSurface)
	if !ok || surface.session == nil {
		return nil, errors.New("takeover frames: the page is not a headless agent surface")
	}
	return surface.session, nil
}

type takeoverFramesConfig struct {
	// pages resolves the admitted park's target to its page; never a request value.
	pages func(takeoverTarget) (takeoverFrameSource, error)
	// inputs, when set, resolves the same page for the viewer's text messages.
	inputs func(takeoverTarget) (takeoverInputPage, error)
	// ticks, when set, replaces the cadence ticker; stop releases it.
	ticks func() (tick <-chan time.Time, stop func())
	// beforeWrite, when set, runs before each frame write; it is the rendezvous that parks a write.
	beforeWrite func(context.Context)
	// afterUpgrade, when set, runs between a successful upgrade and the stream's
	// start; it is the rendezvous that holds an upgrade pending, and closing closes on shutdown.
	afterUpgrade func(closing <-chan struct{})
}

// takeoverFrames is the listener's routes: the prompt and the frame streams.
type takeoverFrames struct {
	l   *takeoverListener
	cfg takeoverFramesConfig
	csp string
	// input is one per listener, so its one-event bound holds across viewers.
	input *takeoverInput

	mu       sync.Mutex
	closed   bool
	closing  chan struct{} // closed once by close, before it drains
	handlers int           // upgrade handlers entered and not yet returned
	drained  sync.WaitGroup
	streams  map[*takeoverStream]struct{}
	changed  chan struct{} // closed and replaced when a handler or stream starts or ends
}

func takeoverFramesRoutes(cfg takeoverFramesConfig) func(*takeoverListener) takeoverRoutes {
	return func(l *takeoverListener) takeoverRoutes {
		return &takeoverFrames{l: l, cfg: cfg, csp: takeoverPageCSP(l.expectedHost), closing: make(chan struct{}),
			input:   newTakeoverInput(l, cfg.inputs),
			streams: map[*takeoverStream]struct{}{}, changed: make(chan struct{})}
	}
}

// enter registers an upgrade handler before it admits anyone; a closing listener refuses it.
func (f *takeoverFrames) enter() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.closed {
		return false
	}
	f.handlers++
	f.drained.Add(1)
	f.notifyLocked()
	return true
}

func (f *takeoverFrames) leave() {
	f.mu.Lock()
	f.handlers--
	f.notifyLocked()
	f.mu.Unlock()
	f.drained.Done()
}

// takeoverPageCSP allows only the page's own inline script and style, blob
// images and the same-listener socket.
func takeoverPageCSP(host string) string {
	return "default-src 'none'; script-src " + takeoverInlineHash("script") + "; style-src " + takeoverInlineHash("style") +
		"; img-src blob:; connect-src ws://" + host + "; form-action 'none'; frame-ancestors 'none'; base-uri 'none'"
}

func takeoverInlineHash(tag string) string {
	_, rest, _ := bytes.Cut(takeoverPage, []byte("<"+tag+">"))
	body, _, _ := bytes.Cut(rest, []byte("</"+tag+">"))
	sum := sha256.Sum256(body)
	return "'sha256-" + base64.StdEncoding.EncodeToString(sum[:]) + "'"
}

func (f *takeoverFrames) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	switch r.URL.Path {
	case takeoverPagePath:
		f.servePage(w, r)
	case takeoverFramesPath:
		f.serveFrames(w, r)
	default:
		http.NotFound(w, r)
	}
}

// servePage answers a top-level GET with the same generic prompt for any
// query: it reads no target, ticket or credential and admits nothing.
func (f *takeoverFrames) servePage(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "takeover refused: the page needs GET", http.StatusMethodNotAllowed)
		return
	}
	h := w.Header()
	h.Set("Content-Type", "text/html; charset=utf-8")
	h.Set("Cache-Control", "no-store")
	h.Set("Referrer-Policy", "no-referrer")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Content-Security-Policy", f.csp)
	_, _ = w.Write(takeoverPage)
}

// serveFrames checks the handshake shape, Host and Origin and the one
// credential offer before listener admission, and switches protocols only for its viewer.
func (f *takeoverFrames) serveFrames(w http.ResponseWriter, r *http.Request) {
	if !f.enter() {
		http.Error(w, takeoverRefuse(takeoverListenerClosing).Error(), http.StatusServiceUnavailable)
		return
	}
	defer f.leave()
	if r.Method != http.MethodGet || !websocket.IsWebSocketUpgrade(r) ||
		r.Header.Get("Sec-Websocket-Version") != "13" || r.Header.Get("Sec-Websocket-Key") == "" {
		http.Error(w, takeoverRefuse(takeoverUpgradeMalformed).Error(), http.StatusBadRequest)
		return
	}
	origins := r.Header.Values("Origin")
	if err := f.l.checkHeaders(r.Host, origins); err != nil {
		http.Error(w, err.Error(), http.StatusForbidden)
		return
	}
	credential, err := takeoverCredentialOffer(r.Header.Values("Sec-Websocket-Protocol"))
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	query := r.URL.Query()
	viewer, err := f.l.admit(takeoverAdmission{
		host: r.Host, origins: origins, ticket: query.Get("ticket"), credential: credential,
		target: takeoverTarget{session: query.Get("session"), tab: query.Get("tab")}, hold: true,
	})
	if err != nil {
		http.Error(w, err.Error(), http.StatusForbidden)
		return
	}
	var source takeoverFrameSource
	if f.cfg.pages != nil {
		source, err = f.cfg.pages(viewer.park.target)
	}
	if source == nil || err != nil {
		f.l.endViewer(viewer)
		http.Error(w, takeoverRefuse(takeoverPageUnavailable).Error(), http.StatusServiceUnavailable)
		return
	}
	upgrader := websocket.Upgrader{
		ReadBufferSize: takeoverInboundMaxBytes, WriteBufferSize: 64 << 10, HandshakeTimeout: takeoverHandshakeWait,
		Subprotocols: []string{takeoverSubprotocol},
		CheckOrigin:  func(*http.Request) bool { return true }, // checkHeaders and admit checked the exact Origin
		Error: func(w http.ResponseWriter, _ *http.Request, status int, _ error) {
			http.Error(w, "takeover refused: upgrade failed", status)
		},
	}
	conn, err := upgrader.Upgrade(w, r, nil)
	if err != nil {
		f.l.endViewer(viewer)
		return
	}
	if f.cfg.afterUpgrade != nil {
		f.cfg.afterUpgrade(f.closing)
	}
	f.start(conn, viewer, source)
}

// takeoverCredentialOffer accepts exactly one header listing the fixed
// subprotocol and one bounded, strict base64url credential offer.
func takeoverCredentialOffer(values []string) ([]byte, error) {
	malformed := takeoverRefuse(takeoverOfferMalformed)
	if len(values) != 1 {
		return nil, malformed
	}
	parts := strings.Split(values[0], ",")
	if len(parts) != 2 {
		return nil, malformed
	}
	fixed, offer := false, ""
	for _, p := range parts {
		p = strings.TrimSpace(p)
		switch {
		case p == takeoverSubprotocol && !fixed:
			fixed = true
		case strings.HasPrefix(p, takeoverCredentialPrefix) && offer == "":
			offer = p[len(takeoverCredentialPrefix):]
		default:
			return nil, malformed
		}
	}
	if !fixed || offer == "" || len(offer) > base64.RawURLEncoding.EncodedLen(takeoverMaxCredentialBytes) {
		return nil, malformed
	}
	credential, err := base64.RawURLEncoding.Strict().DecodeString(offer)
	if err != nil || len(credential) == 0 {
		return nil, malformed
	}
	return credential, nil
}
