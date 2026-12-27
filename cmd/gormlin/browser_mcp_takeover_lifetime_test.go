//go:build unix

package main

// browser_mcp_takeover_lifetime_test.go covers park lifetime.

import (
	"encoding/json"
	"sync"
	"testing"
	"testing/synctest"
	"time"
)

// A session has at most one parked call, its ticket is live
// only while that exact park lasts, and every end (deadline, client cancel,
// disconnect, blocked stdout) invalidates the ticket and frees the slot once,
// without reviving on a late reply.
func TestBrowserTakeoverParkLifetime(t *testing.T) {
	// Class 6: a parked tab outlives the idle close, and losing its page, renderer, lease or client revokes the link.
	for _, end := range []string{"retirement", "renderer", "lease", "disconnect"} {
		t.Run(end, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				n, pool := newFakeHeadlessPool(t)
				a := newFakeMCPClient(t, pool)
				a.tab = a.openTab(t)
				b := a.openTab(t)
				surface := &headlessSurface{changed: make(chan struct{})}
				if end == "renderer" {
					a.session.mu.Lock()
					page := &a.session.tabs[a.tab].sib.page
					page.host, page.alive = surface, surface.alive
					a.session.mu.Unlock()
				}
				r := newTakeoverMCPRig(t)
				c, e := r.parkTab(t, a, b)
				h := r.handover(t)
				<-time.After(tabIdle + time.Second)
				synctest.Wait()
				if _, err := a.session.takeoverPage(e.target); err != nil || r.ticketState(e.ticket) != takeoverTicketTarget {
					t.Fatal("the idle close took a parked tab")
				}
				switch end {
				case "renderer":
					surface.mu.Lock()
					surface.rendererGone = new(int)
					close(surface.changed)
					surface.changed = make(chan struct{})
					surface.mu.Unlock()
				case "retirement":
					n.creation(1).retire()
				case "lease":
					n.creation(0).retire()
				case "disconnect":
					a.disconnect()
				}
				synctest.Wait()
				if !takeoverTicketDead(r.ticketState(e.ticket)) {
					t.Fatal("lost tab still admitted a ticket")
				}
				waitParkEnded(t, h.park)
				c.cancelNote(t, e.requestID, "takeover ended: tab_closed")
				requireTakeoverRequired(t, c.result(t, 1))
				if _, err := a.session.takeoverPage(e.target); err == nil {
					t.Fatal("lost tab still resolved a page")
				}
			})
		})
	}
	r := newTakeoverMCPRig(t)
	s := r.session("ses-a", "tab-a")
	c := s.connect(t)
	c.initialize(t, browserMCPURLElicitationProtocol, takeoverMCPURLCapable)
	if stats := r.l.stats(); stats.tickets != 0 {
		t.Fatalf("%d tickets before any park", stats.tickets)
	}

	h1, e1 := c.park(t, r, 1)
	c.call(t, 2, `{"action":"request_takeover","reason":"again"}`)
	requireRefusal(t, c.result(t, 2), errBrowserMCPTakeoverBusy.Error())
	r.noHandover(t, "a second park")
	if stats := r.l.stats(); stats.tickets != 1 {
		t.Fatalf("a refused second park left %d tickets, want 1", stats.tickets)
	}

	// The fixed deadline ends the park: the outstanding form is cancelled, then the call answers.
	r.expire(t)
	c.cancelNote(t, e1.requestID)
	requireTakeoverRequired(t, c.result(t, 1))
	waitParkEnded(t, h1.park)
	if state := r.ticketState(e1.ticket); !takeoverTicketDead(state) {
		t.Fatalf("ticket after the deadline: %q", state)
	}

	// A late reply revives nothing, and a new park is a new instance that the stale reply cannot end.
	c.answer(t, e1.requestID, "cancel")
	h2, e2 := c.park(t, r, 3)
	if h2.park == h1.park || e2.elicitationID == e1.elicitationID || e2.requestID == e1.requestID || e2.ticket == e1.ticket {
		t.Fatal("the re-park reused the ended park's instance, IDs or ticket")
	}
	c.answer(t, e1.requestID, "cancel")
	c.ping(t, 4)
	if r.ticketState(e2.ticket) != takeoverTicketTarget || !takeoverTicketDead(r.ticketState(e1.ticket)) {
		t.Fatalf("after a stale reply: live ticket %q, stale ticket %q", r.ticketState(e2.ticket), r.ticketState(e1.ticket))
	}

	// The client's cancellation of the exact call ends its park; the string "3" is another ID than the number 3.
	c.send(t, `{"jsonrpc":"2.0","method":"notifications/cancelled","params":{"requestId":"3"}}`)
	c.ping(t, 4)
	if state := r.ticketState(e2.ticket); state != takeoverTicketTarget {
		t.Fatalf("a cancel of the string \"3\" ended the numeric call 3: ticket %q", state)
	}
	c.send(t, `{"jsonrpc":"2.0","method":"notifications/cancelled","params":{"requestId":3}}`)
	c.cancelNote(t, e2.requestID)
	requireTakeoverRequired(t, c.result(t, 3))
	waitParkEnded(t, h2.park)

	// End before admission: an admission waiting at the compare refuses once the park has ended; the escaped and literal spellings are one ID.
	h3, e3 := c.park(t, r, `"c\u002d5"`)
	held := holdTakeoverCompares(t, r.l)
	admitted := admitAsync(r.l, r.admission(s.target, e3.ticket))
	release := held.wait(t)
	c.send(t, `{"jsonrpc":"2.0","method":"notifications/cancelled","params":{"requestId":"c-5"}}`)
	waitParkEnded(t, h3.park)
	close(release)
	takeoverRefusedWith(t, waitTakeoverResult(t, admitted).err, takeoverParkNotCurrent, e3.ticket)
	r.l.compareSeam = nil
	c.cancelNote(t, e3.requestID)
	requireTakeoverRequired(t, c.result(t, `"c\u002d5"`))

	// Admission before end: the admitted viewer gets no input once the park has ended.
	h4, e4 := c.park(t, r, 6)
	viewer, err := r.l.admit(r.admission(s.target, e4.ticket))
	if err != nil {
		t.Fatalf("admission before the end: %v", err)
	}
	r.expire(t)
	waitParkEnded(t, h4.park)
	if _, err := r.l.grantNativeUnit(viewer, s.target); err == nil {
		t.Fatal("an ended park granted input to its viewer")
	}
	r.l.endViewer(viewer)
	c.cancelNote(t, e4.requestID)
	requireTakeoverRequired(t, c.result(t, 6))

	// Blocked stdout: with a reply's write stalled, the client's cancel still ends the park, and the slot is free once output drains.
	h5, e5 := c.park(t, r, 7)
	stalled := make(chan struct{})
	c.out.hold.Store(&stalled)
	c.send(t, `{"jsonrpc":"2.0","id":70,"method":"tools/list"}`)
	c.stalled(t)
	c.send(t, `{"jsonrpc":"2.0","method":"notifications/cancelled","params":{"requestId":7}}`)
	waitParkEnded(t, h5.park)
	if state := r.ticketState(e5.ticket); !takeoverTicketDead(state) {
		t.Fatalf("ticket after a cancel with stdout blocked: %q", state)
	}
	c.out.hold.Store(nil)
	close(stalled)
	c.reply(t, "70")
	c.cancelNote(t, e5.requestID)
	requireTakeoverRequired(t, c.result(t, 7))

	// Class 2: cancellation reaches a takeover waiting behind an evaluation even when stdout stalls.
	entered, resume := make(chan struct{}), make(chan struct{})
	free := sync.OnceFunc(func() { close(resume) })
	defer free()
	s.page.mu.Lock()
	s.page.inEvaluate = syncOnceHook(entered, resume)
	s.page.mu.Unlock()
	c.call(t, 89, `{"action":"evaluate","script":"read"}`)
	wantClosed(t, entered, "evaluation before queued takeover")
	tickets, armed := r.l.stats().tickets, len(r.deadlines)
	r.ready.Store(true)
	first := make(chan struct{})
	c.out.hold.Store(&first)
	c.send(t, `{"jsonrpc":"2.0","id":90,"method":"tools/list"}`)
	c.stalled(t)
	c.call(t, 91, `{"action":"request_takeover","reason":"sign in"}`)
	c.send(t, `{"jsonrpc":"2.0","id":92,"method":"tools/list"}`)
	second := make(chan struct{})
	c.out.hold.Store(&second)
	close(first)
	c.reply(t, "90")
	var next takeoverMCPWire
	if blocked := c.stalled(t); json.Unmarshal(blocked, &next) != nil || next.Method != "" || string(next.ID) != "92" {
		t.Fatal("tools/list did not pass the queued takeover")
	}
	c.send(t, `{"jsonrpc":"2.0","method":"notifications/cancelled","params":{"requestId":91}}`)
	c.send(t, `{"jsonrpc":"2.0","id":93,"method":"tools/list"}`)
	c.out.hold.Store(nil)
	close(second)
	c.reply(t, "92")
	c.reply(t, "93")
	free()
	c.result(t, 89)
	requireTakeoverRequired(t, c.result(t, 91))
	r.ready.Store(false)
	r.noHandover(t, "a call cancelled while queued")
	if stats := r.l.stats(); stats.tickets != tickets || len(r.deadlines) != armed {
		t.Fatalf("a call cancelled while queued minted %d tickets (had %d) and armed %d park deadlines (had %d)", stats.tickets, tickets, len(r.deadlines), armed)
	}
	// A stale cancel of 91 and an unmatched one of 94 sent ahead of its call bind to no later call that reuses the ID.
	c.send(t, `{"jsonrpc":"2.0","method":"notifications/cancelled","params":{"requestId":91}}`)
	c.send(t, `{"jsonrpc":"2.0","method":"notifications/cancelled","params":{"requestId":94}}`)
	for _, id := range []int{91, 94} {
		_, e := c.park(t, r, id)
		c.answer(t, e.requestID, "cancel")
		requireTakeoverRequired(t, c.result(t, id))
	}

	// Expiry is read under the park's lock: a handover that answers after the absolute deadline mints nothing.
	minted := r.l.stats().tickets
	c.call(t, 71, `{"action":"request_takeover","reason":"sign in"}`)
	h7 := r.handover(t)
	r.clock.advance(browserMCPTakeoverDeadline)
	h7.reply <- nil
	requireTakeoverRequired(t, c.result(t, 71))
	waitParkEnded(t, h7.park)
	if stats := r.l.stats(); stats.tickets > minted {
		t.Fatalf("a handover after the deadline minted: %d tickets, had %d", stats.tickets, minted)
	}

	// A hand-back after the absolute deadline is no hand-back: the form is cancelled and the call answers takeover_required.
	h8, e8 := c.park(t, r, 72)
	r.clock.advance(browserMCPTakeoverDeadline)
	close(h8.back)
	c.cancelNote(t, e8.requestID)
	requireTakeoverRequired(t, c.result(t, 72))

	// Disconnect ends the park and the call is still answered.
	h6, e6 := c.park(t, r, 8)
	_ = c.in.Close()
	waitParkEnded(t, h6.park)
	c.cancelNote(t, e6.requestID)
	requireTakeoverRequired(t, c.result(t, 8))
	if state := r.ticketState(e6.ticket); !takeoverTicketDead(state) {
		t.Fatalf("ticket after disconnect: %q", state)
	}

	// Disconnect while a ready handover waits on the park's lock: the mint sees the ended connection and mints nothing.
	d := r.session("ses-d", "tab-d")
	cd := d.connect(t)
	cd.initialize(t, browserMCPURLElicitationProtocol, takeoverMCPURLCapable)
	minted = r.l.stats().tickets
	cd.call(t, 1, `{"action":"request_takeover","reason":"sign in"}`)
	hd := r.handover(t)
	d.server.takeover.mu.Lock()
	hd.reply <- nil
	_ = cd.in.Close()
	select {
	case <-hd.conn.ended:
	case <-time.After(5 * time.Second):
		d.server.takeover.mu.Unlock()
		t.Fatal("the connection did not end within 5 s of the end of input")
	}
	d.server.takeover.mu.Unlock()
	requireTakeoverRequired(t, cd.result(t, 1))
	waitParkEnded(t, hd.park)
	if stats := r.l.stats(); stats.tickets > minted {
		t.Fatalf("a handover after disconnect minted: %d tickets, had %d", stats.tickets, minted)
	}

	checkTakeoverTransitions(t, r)
}
