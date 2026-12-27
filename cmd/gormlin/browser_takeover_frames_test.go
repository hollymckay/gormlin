//go:build unix

package main

// browser_takeover_frames_test.go covers frame admission.

import (
	"bytes"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
)

// The ticket URL serves a prompt that admits nothing, and only the
// browser-shaped upgrade with the exact Host, Origin, credential and a live
// ticket for the current park gets the one viewer stream, released on every end.
func TestBrowserTakeoverFramesAdmission(t *testing.T) {
	ui := newTakeoverUI(t)
	page := newTakeoverBench(t, ui)
	paintTakeover(t, page, 16, 16, 200, 30, 30)
	fx := startTakeoverFrames(t, map[takeoverTarget]takeoverFrameSource{takeoverTestTarget: page}, false)
	l := fx.l
	p := beginTestPark(t, l)
	ticket := mintTestTicket(t, l, p)
	unchanged := func(step string, want takeoverStats) {
		t.Helper()
		if got := l.stats(); got != want {
			t.Fatalf("%s: stats %+v, want %+v", step, got, want)
		}
	}

	pageURL := "http://" + l.addr() + takeoverPagePath + "?" + url.Values{"session": {"ses-a"}, "tab": {"tab-1"}, "ticket": {ticket}}.Encode()
	client := &http.Client{Timeout: 5 * time.Second}
	get := func(host string) (*http.Response, []byte) {
		t.Helper()
		req, _ := http.NewRequest(http.MethodGet, pageURL, nil)
		req.Host = host
		resp, err := client.Do(req)
		if err != nil {
			t.Fatalf("GET prompt: %v", err)
		}
		defer resp.Body.Close()
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		return resp, body
	}
	resp, body := get(l.expectedHost)
	h := resp.Header
	csp := h.Get("Content-Security-Policy")
	if resp.StatusCode != http.StatusOK || h.Get("Content-Type") != "text/html; charset=utf-8" ||
		h.Get("Cache-Control") != "no-store" || h.Get("Referrer-Policy") != "no-referrer" ||
		!strings.Contains(csp, "default-src 'none'") || !strings.Contains(csp, "frame-ancestors 'none'") ||
		!strings.Contains(csp, "connect-src ws://"+l.expectedHost+";") || !bytes.Equal(body, takeoverPage) {
		t.Fatalf("prompt: status %d headers %v", resp.StatusCode, h)
	}
	if strings.Contains(string(body), ticket) || strings.Contains(string(body), "ses-a") {
		t.Fatal("the prompt carries target data")
	}
	if resp, _ := get("evil.example:80"); resp.StatusCode != http.StatusForbidden {
		t.Fatalf("prompt for a foreign Host: status %d, want 403", resp.StatusCode)
	}
	unchanged("prompt", takeoverStats{tickets: 1})

	good := fx.browserDial(ticket)
	bad := func(edit func(*takeoverDial)) takeoverDial {
		d := good
		d.protocols = append([]string(nil), good.protocols...)
		edit(&d)
		return d
	}
	fx.refusedUpgrade(t, bad(func(d *takeoverDial) { d.host = "evil.example:80" }), http.StatusForbidden, takeoverHostMismatch)
	fx.refusedUpgrade(t, bad(func(d *takeoverDial) { d.origin = "" }), http.StatusForbidden, takeoverOriginMissing)
	fx.refusedUpgrade(t, bad(func(d *takeoverDial) { d.origin = "http://evil.example" }), http.StatusForbidden, takeoverOriginForeign)
	fx.refusedUpgrade(t, bad(func(d *takeoverDial) { d.protocols = []string{takeoverSubprotocol} }), http.StatusBadRequest, takeoverOfferMalformed)
	fx.refusedUpgrade(t, bad(func(d *takeoverDial) { d.protocols = append(d.protocols, takeoverOffer("x")) }), http.StatusBadRequest, takeoverOfferMalformed)
	fx.refusedUpgrade(t, bad(func(d *takeoverDial) { d.protocols = d.protocols[1:] }), http.StatusBadRequest, takeoverOfferMalformed)
	unchanged("refused before the comparison", takeoverStats{tickets: 1})
	fx.refusedUpgrade(t, bad(func(d *takeoverDial) { d.protocols[1] = takeoverOffer("wrong") }), http.StatusForbidden, takeoverCredentialRefused)
	fx.refusedUpgrade(t, bad(func(d *takeoverDial) { d.ticket = "not-a-ticket" }), http.StatusForbidden, takeoverTicketUnknown)
	fx.refusedUpgrade(t, bad(func(d *takeoverDial) { d.target.tab = "tab-2" }), http.StatusForbidden, takeoverTicketTarget)
	unchanged("refused", takeoverStats{charged: 1, comparisons: 1, tickets: 1})

	conn := fx.admitViewer(t, good)
	unchanged("admitted", takeoverStats{charged: 1, comparisons: 2, viewer: true})
	fx.tick(t)
	readTakeoverFrame(t, conn, 16, 16, 200, 30, 30)
	second := mintTestTicket(t, l, p)
	fx.refusedUpgrade(t, fx.browserDial(second), http.StatusForbidden, takeoverSlotTaken)
	fx.refusedUpgrade(t, good, http.StatusForbidden, takeoverTicketUnknown)

	_ = conn.Close()
	fx.waitIdle(t)
	conn = fx.admitViewer(t, fx.browserDial(second))
	stale := mintTestTicket(t, l, p)
	l.endPark(p)
	takeoverStreamEnded(t, conn)
	fx.waitIdle(t)
	p = beginTestPark(t, l)
	fx.refusedUpgrade(t, fx.browserDial(stale), http.StatusForbidden, takeoverParkNotCurrent)

	for _, firstWins := range []bool{true, false} {
		hold := holdTakeoverCompares(t, l)
		a, b := fx.browserDial(mintTestTicket(t, l, p)), fx.browserDial(mintTestTicket(t, l, p))
		type outcome struct {
			conn *websocket.Conn
			resp *http.Response
			err  error
		}
		dialAsync := func(d takeoverDial) chan outcome {
			out := make(chan outcome, 1)
			go func() { c, r, err := fx.dial(d); out <- outcome{c, r, err} }()
			return out
		}
		aOut := dialAsync(a)
		aRelease := hold.wait(t)
		bOut := dialAsync(b)
		bRelease := hold.wait(t)
		winRelease, loseRelease, winOut, loseOut := aRelease, bRelease, aOut, bOut
		if !firstWins {
			winRelease, loseRelease, winOut, loseOut = bRelease, aRelease, bOut, aOut
		}
		close(winRelease)
		var won outcome
		select {
		case won = <-winOut:
		case <-time.After(5 * time.Second):
			t.Fatal("the released upgrade did not return within 5 s")
		}
		if won.err != nil {
			t.Fatalf("first claim (firstWins=%t): %v status %d", firstWins, won.err, takeoverStatus(won.resp))
		}
		close(loseRelease)
		var lost outcome
		select {
		case lost = <-loseOut:
		case <-time.After(5 * time.Second):
			t.Fatal("the second upgrade did not return within 5 s")
		}
		if lost.err == nil || takeoverStatus(lost.resp) != http.StatusForbidden {
			t.Fatalf("second claim (firstWins=%t): status %d, want 403 %s", firstWins, takeoverStatus(lost.resp), takeoverSlotTaken)
		}
		l.compareSeam = nil
		_ = won.conn.Close()
		fx.waitIdle(t)
	}

	other := takeoverTarget{session: "ses-a", tab: "tab-2"}
	po, err := l.beginPark(other)
	if err != nil {
		t.Fatal(err)
	}
	failed := fx.browserDial(mintTestTicket(t, l, po))
	failed.target = other
	fx.refusedUpgrade(t, failed, http.StatusServiceUnavailable, takeoverPageUnavailable)
	if l.stats().viewer {
		t.Fatal("a failed upgrade kept the viewer claim")
	}
	fx.refusedUpgrade(t, failed, http.StatusForbidden, takeoverTicketUnknown)
	early := fx.browserDial(mintTestTicket(t, l, p))
	if answer := fx.earlyDataUpgrade(t, early); strings.HasPrefix(answer, "HTTP/1.1 101") {
		t.Fatal("an upgrade with data before its handshake completed switched protocols")
	}
	fx.waitIdle(t)
	fx.refusedUpgrade(t, early, http.StatusForbidden, takeoverTicketUnknown)
	conn = fx.admitViewer(t, fx.browserDial(mintTestTicket(t, l, p)))

	l.close()
	takeoverStreamEnded(t, conn)
	if n, _ := fx.f.active(); n != 0 || l.stats().viewer {
		t.Fatalf("after shutdown: %d streams, viewer %t; want none", n, l.stats().viewer)
	}

	// A second listener, because the first is closed: an upgrade that switched
	// protocols but has not started its stream is tracked and drained by shutdown.
	fx2 := startTakeoverFrames(t, map[takeoverTarget]takeoverFrameSource{takeoverTestTarget: page}, false)
	fx2.holdUpgrade.Store(true)
	pending := fx2.browserDial(mintTestTicket(t, fx2.l, beginTestPark(t, fx2.l)))
	dialed := make(chan *websocket.Conn, 1)
	go func() {
		c, _, err := fx2.dial(pending)
		if err != nil {
			c = nil
		}
		dialed <- c
	}()
	fx2.parkedUpgrade(t)
	if n, _ := fx2.f.active(); n != 1 || !fx2.l.stats().viewer {
		t.Fatalf("pending upgrade: %d tracked, viewer %t; want 1 tracked holding the claim", n, fx2.l.stats().viewer)
	}
	var pendingConn *websocket.Conn
	select {
	case pendingConn = <-dialed:
	case <-time.After(5 * time.Second):
		t.Fatal("the held upgrade's dial did not return within 5 s")
	}
	if pendingConn == nil {
		t.Fatal("the held upgrade did not switch protocols")
	}
	t.Cleanup(func() { _ = pendingConn.Close() })
	fx2.l.close()
	if n, _ := fx2.f.active(); n != 0 || fx2.l.stats().viewer {
		t.Fatalf("after shutdown with a pending upgrade: %d tracked, viewer %t; want none", n, fx2.l.stats().viewer)
	}
	takeoverStreamEnded(t, pendingConn)
}
