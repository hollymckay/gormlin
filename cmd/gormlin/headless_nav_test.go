package main

import (
	"context"
	"encoding/binary"
	"io"
	"log/slog"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/jeffpierce/gormlin/internal/bridge"
	"github.com/jeffpierce/gormlin/internal/browser/cef"
	"github.com/jeffpierce/gormlin/internal/egress"
	"github.com/jeffpierce/gormlin/internal/tools"
)

// stopOnlyNavigator records stops; its nil embedded interface panics on any
// other command, so a stop routed elsewhere fails the test.
type stopOnlyNavigator struct {
	headlessNavigator
	stops int
	err   error
}

func (n *stopOnlyNavigator) Stop(context.Context) error {
	n.stops++
	return n.err
}

// A worker's stop is answered from the
// dispatch alone, so an agent is never left waiting on a document that a
// cancelled load will not produce, and a closed browser is named as the cause.
func TestHeadlessStopReceipt(t *testing.T) {
	gone := &cef.DispatchError{Code: "agent_browser_gone", Cause: cef.ErrCloseTargetGone}
	cases := map[string]struct {
		loading     bool
		stopErr     error
		wantOutcome string
		wantCode    string
		wantStarted bool
	}{
		"navigation in flight":    {loading: true, wantOutcome: "issued", wantStarted: true},
		"no navigation in flight": {loading: false, wantOutcome: "issued", wantStarted: true},
		"browser already closed":  {loading: true, stopErr: gone, wantOutcome: "rejected", wantCode: "agent_browser_gone"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			// No pump runs and nothing closes changed: no document event ever follows.
			surface := &headlessSurface{session: &cef.AgentSession{FetchSession: &cef.FetchSession{}},
				targetID: "headless:0", loading: c.loading, changed: make(chan struct{})}
			commands := &stopOnlyNavigator{err: c.stopErr}
			b := &browserWiring{log: slog.New(slog.NewTextHandler(io.Discard, nil))}
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()

			r := b.headlessNavigationOn(surface, commands)(ctx, bridge.BrowserActionStop, "")

			if commands.stops != 1 {
				t.Errorf("stop commands dispatched = %d, want 1", commands.stops)
			}
			if r.Action != bridge.BrowserActionStop || r.Outcome != c.wantOutcome || r.ErrorCode != c.wantCode || r.EffectStarted != c.wantStarted {
				t.Errorf("receipt action=%q outcome=%q error_code=%q effect_started=%v, want stop %q %q %v",
					r.Action, r.Outcome, r.ErrorCode, r.EffectStarted, c.wantOutcome, c.wantCode, c.wantStarted)
			}
			if r.ObservationWait != "" {
				t.Errorf("stop waited on a document: observation_wait=%q, want none", r.ObservationWait)
			}
			if r.ObservedState.Loading != c.loading {
				t.Errorf("stop changed loading to %v without a native event", r.ObservedState.Loading)
			}
		})
	}
}

// recordingNavigator records navigations and stops; its nil embedded interface
// panics on any other command. A navigation completes its document before
// returning, because no pump runs here to deliver the native load event.
type recordingNavigator struct {
	headlessNavigator
	surface   *headlessSurface
	navigated []string
	stops     int
}

func (n *recordingNavigator) Navigate(_ context.Context, url string) error {
	n.navigated = append(n.navigated, url)
	n.surface.mu.Lock()
	n.surface.document++
	n.surface.loading = false
	n.surface.mu.Unlock()
	return nil
}

func (n *recordingNavigator) Stop(context.Context) error {
	n.stops++
	return nil
}

// oneNameResolver resolves name to address over an in-memory pipe and no other
// name, so the test reaches no DNS. The reply uses DNS-over-TCP framing, which
// the Go resolver expects on a connection that is not a net.PacketConn.
func oneNameResolver(name, address string) *net.Resolver {
	serve := func(conn net.Conn) {
		defer conn.Close()
		for {
			_ = conn.SetDeadline(time.Now().Add(5 * time.Second)) // bounds every read and write below
			var size [2]byte
			if _, err := io.ReadFull(conn, size[:]); err != nil {
				return
			}
			query := make([]byte, binary.BigEndian.Uint16(size[:]))
			if _, err := io.ReadFull(conn, query); err != nil {
				return
			}
			var labels []string
			i := 12
			for i < len(query) && query[i] != 0 {
				n := int(query[i])
				if i+1+n > len(query) {
					return
				}
				labels = append(labels, string(query[i+1:i+1+n]))
				i += 1 + n
			}
			if i+5 > len(query) {
				return
			}
			known := strings.EqualFold(strings.Join(labels, "."), name)
			reply := []byte{0, 0, query[0], query[1], 0x81, 0x83, 0, 1, 0, 0, 0, 0, 0, 0}
			reply = append(reply, query[12:i+5]...)
			if known {
				reply[5] = 0x80
			}
			if known && binary.BigEndian.Uint16(query[i+1:]) == 1 { // an A query
				reply[9] = 1
				reply = append(reply, 0xC0, 0x0C, 0, 1, 0, 1, 0, 0, 0, 60, 0, 4)
				reply = append(reply, net.ParseIP(address).To4()...)
			}
			binary.BigEndian.PutUint16(reply, uint16(len(reply)-2))
			if _, err := conn.Write(reply); err != nil {
				return
			}
		}
	}
	return &net.Resolver{PreferGo: true, Dial: func(context.Context, string, string) (net.Conn, error) {
		client, server := net.Pipe()
		go serve(server)
		return client, nil
	}}
}

// A navigation from the browser MCP face is held
// to the face's fixed policy whatever the agent's policy admits, and a face
// call with no guard to check it never reaches the browser.
func TestHeadlessNavigationBrowserMCPFaceRefuses(t *testing.T) {
	face := tools.Origin{Kind: "browser-mcp", ID: "browser-mcp"}
	worker := tools.Origin{Kind: "dag-task", ID: "worker"}
	navigate, stop := bridge.BrowserActionNavigate, bridge.BrowserActionStop
	cases := map[string]struct {
		origin      tools.Origin
		bare        bool // no guard wired
		action, url string
		wantOutcome string
		wantCode    string
		wantIssued  int
		wantStops   int
	}{
		"face data url":              {origin: face, action: navigate, url: "data:text/html,x", wantOutcome: "rejected", wantCode: "egress_denied"},
		"face loopback":              {origin: face, action: navigate, url: "http://127.0.0.1/", wantOutcome: "rejected", wantCode: "egress_denied"},
		"face with no guard":         {origin: face, bare: true, action: navigate, url: "https://public.test/", wantOutcome: "rejected", wantCode: "egress_check_failed"},
		"face blank with no guard":   {origin: face, bare: true, action: navigate, url: "about:blank", wantOutcome: "rejected", wantCode: "egress_check_failed"},
		"face public https":          {origin: face, action: navigate, url: "https://public.test/", wantOutcome: "issued", wantIssued: 1},
		"face unresolvable":          {origin: face, action: navigate, url: "https://missing.test/", wantOutcome: "rejected", wantCode: "egress_check_failed"},
		"worker data url":            {origin: worker, action: navigate, url: "data:text/html,x", wantOutcome: "issued", wantIssued: 1},
		"worker loopback":            {origin: worker, action: navigate, url: "http://127.0.0.1/", wantOutcome: "issued", wantIssued: 1},
		"face stop with no guard":    {origin: face, bare: true, action: stop, wantOutcome: "issued", wantStops: 1},
		"face stop ignores its text": {origin: face, bare: true, action: stop, url: "data:text/html,x", wantOutcome: "issued", wantStops: 1},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			// No pump runs and nothing closes changed: only the navigator completes a document.
			surface := &headlessSurface{session: &cef.AgentSession{FetchSession: &cef.FetchSession{}},
				targetID: "headless:0", loading: true, changed: make(chan struct{})}
			commands := &recordingNavigator{surface: surface}
			b := &browserWiring{log: slog.New(slog.NewTextHandler(io.Discard, nil))}
			if !c.bare {
				b.egress = &egress.Guard{Resolver: oneNameResolver("public.test", "93.184.216.34")}
			}
			ctx, cancel := context.WithTimeout(tools.WithOrigin(context.Background(), c.origin), 5*time.Second)
			defer cancel()

			r := b.headlessNavigationOn(surface, commands)(ctx, c.action, c.url)

			if len(commands.navigated) != c.wantIssued || commands.stops != c.wantStops {
				t.Errorf("dispatched navigations=%q stops=%d, want %d and %d", commands.navigated, commands.stops, c.wantIssued, c.wantStops)
			}
			if c.wantIssued == 1 && len(commands.navigated) == 1 && commands.navigated[0] != c.url {
				t.Errorf("dispatched %q, want the requested %q", commands.navigated[0], c.url)
			}
			if r.Outcome != c.wantOutcome || r.ErrorCode != c.wantCode || r.EffectStarted != (c.wantOutcome == "issued") {
				t.Errorf("receipt outcome=%q error_code=%q effect_started=%v error=%q, want %q %q",
					r.Outcome, r.ErrorCode, r.EffectStarted, r.Error, c.wantOutcome, c.wantCode)
			}
			if r.OriginKind != c.origin.Kind {
				t.Errorf("receipt origin_kind=%q, want %q", r.OriginKind, c.origin.Kind)
			}
			wantWait := ""
			if c.wantIssued == 1 {
				wantWait = "new_document_observed"
			}
			if r.ObservationWait != wantWait {
				t.Errorf("observation_wait=%q, want %q", r.ObservationWait, wantWait)
			}
		})
	}
}
