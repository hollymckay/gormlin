package main

// browser_takeover_mcp_park.go covers takeover parking.

import (
	"context"
	"errors"
	"net/url"
	"time"

	"github.com/jeffpierce/gormlin/internal/seam"
)

// browserMCPPark binds a listener park to its call and one elicitation.
type browserMCPPark struct {
	tab           *browserMCPTab
	listener      *takeoverPark
	call          *browserMCPCallSlot
	requestID     string // the elicitation request's JSON-RPC ID; "" until it is sent
	elicitationID string
	replied       bool // a matched reply arrived, so the request is no longer outstanding
	over          bool
	cause         string
	ended         chan struct{}
	// expires is creation plus browserMCPTakeoverDeadline on the listener's clock; deadline fires then, and the lock reads expires because a select may take another ready case first.
	expires      time.Time
	deadline     <-chan time.Time
	stopDeadline func()
}

const (
	browserMCPTakeoverHandedBack = "handed_back"
	browserMCPTakeoverCancelled  = "elicitation_cancelled"
	browserMCPTakeoverClient     = "client_cancelled"
	browserMCPTakeoverGone       = "disconnected"
	browserMCPTakeoverAborted    = "aborted"
	browserMCPTakeoverTimeout    = "timeout"
	browserMCPTakeoverRefused    = "mint_refused"
	browserMCPTakeoverTabClosed  = "tab_closed"
)

// requestTakeover is the family's takeover signal for this server: it parks
// the call on the connection's session and the family's active tab, runs the
// handover, mints only for that live park, elicits the URL and waits for the
// park's one end. Nothing here is replayed after it.
func (s *browserMCPServer) requestTakeover(ctx context.Context, activeTab string) (bool, error) {
	slot, _ := ctx.Value(browserMCPCallSlotKey{}).(*browserMCPCallSlot)
	if slot == nil || slot.conn == nil {
		return false, errBrowserMCPTakeoverNoCall
	}
	t := s.takeover
	if t == nil || t.port.listener == nil || t.port.handover == nil || s.session == "" {
		return false, errBrowserMCPTakeoverUnavailable
	}
	if !slot.conn.urlElicitation.Load() {
		return false, errBrowserMCPTakeoverNoURL
	}
	session, _ := ctx.Value(takeoverSessionKey{}).(*browserMCPSession)
	p, err := t.begin(takeoverTarget{session: s.session, tab: activeTab}, slot, session)
	if errors.Is(err, errBrowserMCPTakeoverCallCancelled) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	defer p.stopDeadline()
	close(slot.parked)
	handoverCtx, cancelHandover := context.WithCancel(ctx)
	defer cancelHandover()
	type handed struct {
		back <-chan struct{}
		err  error
	}
	handedCh := make(chan handed, 1)
	go func() {
		back, err := t.port.handover(handoverCtx, p.listener)
		handedCh <- handed{back, err}
	}()
	var back <-chan struct{}
	life, lease := p.tab.life.Done(), p.tab.sib.lease.done
	native, pump := p.tab.sib.creation.Retired(), p.tab.sib.page.retired
	for {
		changed := p.tab.rendererChange()
		if p.tab.lost() {
			t.finish(p, browserMCPTakeoverTabClosed)
			return p.cause == browserMCPTakeoverHandedBack, nil
		}
		select {
		case <-changed:
		case <-life:
		case <-lease:
		case <-native:
		case <-pump:
		case h := <-handedCh:
			handedCh = nil
			if h.err != nil || h.back == nil {
				t.finish(p, browserMCPTakeoverRefused)
				continue
			}
			back = h.back
			t.elicit(ctx, p)
		case <-back:
			t.handBack(ctx, p)
		case <-p.ended:
			return p.cause == browserMCPTakeoverHandedBack, nil
		case <-ctx.Done():
			t.finish(p, browserMCPTakeoverAborted)
		case <-p.deadline:
			t.finish(p, browserMCPTakeoverTimeout)
		case <-slot.conn.ended:
			t.finish(p, browserMCPTakeoverGone)
		}
	}
}

func (t *browserMCPTakeover) timer() (<-chan time.Time, func()) {
	if t.port.after != nil {
		return t.port.after(browserMCPTakeoverDeadline)
	}
	timer := time.NewTimer(browserMCPTakeoverDeadline)
	return timer.C, func() { timer.Stop() }
}

// begin establishes the exact park before any mint; a call the client already cancelled, or whose slot was released, is not parked, and a second park is refused, never queued.
func (t *browserMCPTakeover) begin(target takeoverTarget, slot *browserMCPCallSlot, session *browserMCPSession) (*browserMCPPark, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if slot.cancelled || slot.retired {
		return nil, errBrowserMCPTakeoverCallCancelled
	}
	if t.park != nil {
		return nil, errBrowserMCPTakeoverBusy
	}
	// Without a session no tab can be held or watched, so nothing is parked.
	if session == nil {
		return nil, errBrowserMCPTakeoverUnavailable
	}
	session.mu.Lock()
	defer session.mu.Unlock()
	tab, err := session.takeoverTabLocked(target)
	if err != nil {
		return nil, err
	}
	listenerPark, err := t.port.listener.beginPark(target)
	if err != nil {
		return nil, errBrowserMCPTakeoverBusy
	}
	tab.gate.enterOperator()
	deadline, stopDeadline := t.timer()
	t.park = &browserMCPPark{tab: tab, listener: listenerPark, call: slot, ended: make(chan struct{}),
		expires: t.port.listener.now().Add(browserMCPTakeoverDeadline), deadline: deadline, stopDeadline: stopDeadline}
	return t.park, nil
}

// Recheck all end conditions because select may choose a simultaneous handover or hand-back.
func (t *browserMCPTakeover) dueLocked(ctx context.Context, p *browserMCPPark) string {
	if p.tab.lost() {
		return browserMCPTakeoverTabClosed
	}
	select {
	case <-p.call.conn.ended:
		return browserMCPTakeoverGone
	default:
	}
	switch {
	case ctx.Err() != nil:
		return browserMCPTakeoverAborted
	case !t.port.listener.now().Before(p.expires):
		return browserMCPTakeoverTimeout
	}
	return ""
}

// elicit mints the ticket for the live park and queues the one URL elicitation; a park that ended, or whose end is due, mints nothing.
func (t *browserMCPTakeover) elicit(ctx context.Context, p *browserMCPPark) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if p.over {
		return
	}
	if due := t.dueLocked(ctx, p); due != "" {
		t.finishLocked(p, due)
		return
	}
	ticket, err := t.port.listener.mint(p.listener)
	if err != nil {
		t.finishLocked(p, browserMCPTakeoverRefused)
		return
	}
	query := url.Values{"session": {p.listener.target.session}, "tab": {p.listener.target.tab}, "ticket": {ticket}}
	link := "http://" + t.port.listener.expectedHost + takeoverPagePath + "?" + query.Encode()
	p.requestID, p.elicitationID = "gormlin-takeover-"+string(seam.NewOpaqueID()), string(seam.NewOpaqueID())
	p.call.conn.send(map[string]any{"jsonrpc": "2.0", "id": p.requestID, "method": "elicitation/create",
		"params": map[string]any{"mode": "url", "message": browserMCPTakeoverMessage, "url": link, "elicitationId": p.elicitationID}})
}
