//go:build unix

package main

// browser_mcp_takeover_transitions_test.go covers park transition checks.

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
)

func checkTakeoverTransitions(t *testing.T, r *takeoverMCPRig) {
	// An end already due at a transition wins whichever select arm ran: on a fresh park with its deadline live, an ended
	// connection, a cancelled call context or a lost tab alone ends the park with that cause, mints nothing and is no hand-back.
	for _, transition := range []string{"elicit", "handBack"} {
		for _, due := range []string{browserMCPTakeoverGone, browserMCPTakeoverAborted, browserMCPTakeoverTabClosed} {
			fixed := r.session("ses-f", "tab-f")
			f := fixed.server.takeover
			conn := newBrowserMCPConn()
			ctx, cancel := context.WithCancel(context.Background())
			p, err := f.begin(takeoverTarget{session: "ses-f", tab: "tab-f"}, &browserMCPCallSlot{id: json.RawMessage("1"), conn: conn, parked: make(chan struct{})}, fixed.real)
			if err != nil {
				t.Fatalf("%s with %s due: begin: %v", transition, due, err)
			}
			before := r.l.stats().tickets
			switch due {
			case browserMCPTakeoverGone:
				conn.end()
			case browserMCPTakeoverAborted:
				cancel()
			default:
				fixed.lose()
			}
			if transition == "elicit" {
				f.elicit(ctx, p)
			} else {
				f.handBack(ctx, p)
			}
			cancel()
			sent := 0
			_, _ = conn.flush(func(any) error { sent++; return nil })
			select {
			case <-p.ended:
				if p.cause != due || r.l.stats().tickets != before || sent != 0 {
					t.Errorf("%s with %s due ended the park as %q, minted %d tickets and queued %d lines; want %s, none and none",
						transition, due, p.cause, r.l.stats().tickets-before, sent, due)
				}
			default:
				t.Errorf("%s with %s due left the park live and queued %d lines", transition, due, sent)
			}
			f.finish(p, due) // frees the slot after a failed case, so each case gets its own fresh park
			waitParkEnded(t, p.listener)
		}
	}

	// Tracking ends with serve: a line the reader registers after serve returned (as after a write error) is not tracked, and a
	// call whose slot was released before its delayed begin (settle answered it unsettled at stop) never parks or arms a deadline.
	callLine := []byte(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"browser","arguments":{}}}`)
	fixed := r.session("ses-f", "tab-f")
	f := fixed.server.takeover
	gone := newBrowserMCPConn()
	gone.close()
	f.forget(gone)
	late := f.track(gone, callLine)
	f.mu.Lock()
	tracked := len(f.calls)
	f.mu.Unlock()
	if late != nil || tracked != 0 {
		t.Fatalf("a call read after serve returned got slot %v and left %d tracked calls, want none", late != nil, tracked)
	}
	slot := f.track(newBrowserMCPConn(), callLine)
	f.release(slot)
	armed := len(r.deadlines)
	if p, err := f.begin(takeoverTarget{session: "ses-f", tab: "tab-f"}, slot, fixed.real); !errors.Is(err, errBrowserMCPTakeoverCallCancelled) || len(r.deadlines) != armed {
		if p != nil {
			f.finish(p, browserMCPTakeoverAborted)
		}
		t.Fatalf("begin after release returned %v and armed %d park deadlines, want the cancelled-call refusal and none", err, len(r.deadlines)-armed)
	}

	// Class 6: a start without a session has no tab to hold or watch, so it parks nothing.
	armed = len(r.deadlines)
	if p, err := f.begin(takeoverTarget{session: "ses-f", tab: "tab-f"}, f.track(newBrowserMCPConn(), callLine), nil); !errors.Is(err, errBrowserMCPTakeoverUnavailable) || len(r.deadlines) != armed {
		if p != nil {
			f.finish(p, browserMCPTakeoverAborted)
		}
		t.Fatalf("begin without a session returned %v and armed %d park deadlines, want the unavailable refusal and none", err, len(r.deadlines)-armed)
	}

	t.Run("two sessions", func(t *testing.T) {
		a, b := r.session("ses-x", "tab-x"), r.session("ses-y", "tab-y")
		ca, cb := a.connect(t), b.connect(t)
		ca.initialize(t, browserMCPURLElicitationProtocol, takeoverMCPURLCapable)
		cb.initialize(t, browserMCPURLElicitationProtocol, takeoverMCPURLCapable)
		before := r.l.stats().tickets
		ca.call(t, 1, `{"action":"request_takeover","reason":"sign in","tab_id":"tab-y"}`)
		requireRefusal(t, ca.result(t, 1), "active tab only")
		r.noHandover(t, "a mismatched target")
		if stats := r.l.stats(); stats.tickets != before {
			t.Fatalf("a mismatched target minted: %d tickets, had %d", stats.tickets, before)
		}
		ha, ea := ca.park(t, r, 2)
		hb, eb := cb.park(t, r, 2)
		if ha.park.target != a.target || hb.park.target != b.target {
			t.Fatalf("parks %+v and %+v, want each connection's own session and active tab", ha.park.target, hb.park.target)
		}
		for _, foreign := range []takeoverTarget{b.target, {session: a.target.session, tab: b.target.tab}, {session: b.target.session, tab: a.target.tab}} {
			_, err := r.l.admit(r.admission(foreign, ea.ticket))
			takeoverRefusedWith(t, err, takeoverTicketTarget, ea.ticket)
		}
		_, err := r.l.admit(r.admission(a.target, eb.ticket))
		takeoverRefusedWith(t, err, takeoverTicketTarget, eb.ticket)
		ca.answer(t, ea.requestID, "cancel")
		requireTakeoverRequired(t, ca.result(t, 2))
		cb.answer(t, eb.requestID, "cancel")
		requireTakeoverRequired(t, cb.result(t, 2))
	})
}
