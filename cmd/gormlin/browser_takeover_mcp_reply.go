package main

// browser_takeover_mcp_reply.go covers takeover completion.

import (
	"context"
	"encoding/json"
)

// handBack ends p as handed back unless another end was already due, which then wins.
func (t *browserMCPTakeover) handBack(ctx context.Context, p *browserMCPPark) {
	t.mu.Lock()
	defer t.mu.Unlock()
	cause := t.dueLocked(ctx, p)
	if cause == "" {
		cause = browserMCPTakeoverHandedBack
	}
	t.finishLocked(p, cause)
}

func (t *browserMCPTakeover) finish(p *browserMCPPark, cause string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.finishLocked(p, cause)
}

// finishLocked ends p once: its ticket stops admitting under the listener's lock, the
// outstanding form is completed on hand-back and cancelled otherwise, and the
// slot is freed. Every step queues or flips state; none waits on the client.
func (t *browserMCPTakeover) finishLocked(p *browserMCPPark, cause string) {
	if p.over {
		return
	}
	if p.tab.lost() {
		cause = browserMCPTakeoverTabClosed
	}
	p.over, p.cause = true, cause
	t.port.listener.endPark(p.listener)
	p.tab.gate.returnToAgent()
	switch {
	case p.requestID == "":
	case cause == browserMCPTakeoverHandedBack:
		p.call.conn.send(map[string]any{"jsonrpc": "2.0", "method": "notifications/elicitation/complete",
			"params": map[string]any{"elicitationId": p.elicitationID}})
	case !p.replied:
		p.call.conn.send(map[string]any{"jsonrpc": "2.0", "method": "notifications/cancelled",
			"params": map[string]any{"requestId": p.requestID, "reason": "takeover ended: " + cause}})
	}
	if t.park == p {
		t.park = nil
	}
	close(p.ended)
}

// reply matches a client reply by the exact request ID of the live park's
// elicitation; any other is stale. Accepting the form grants nothing and
// resumes nothing; cancel, decline or an error ends the park.
func (t *browserMCPTakeover) reply(id, result json.RawMessage, failed bool) {
	if t == nil {
		return
	}
	var got string
	if json.Unmarshal(id, &got) != nil {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	p := t.park
	if p == nil || p.requestID == "" || p.replied || got != p.requestID {
		return
	}
	p.replied = true
	var answer struct {
		Action string `json:"action"`
	}
	if failed || json.Unmarshal(result, &answer) != nil || answer.Action != "accept" {
		t.finishLocked(p, browserMCPTakeoverCancelled)
	}
}

// cancelled applies the client's cancel to conn's calls with that ID: a tracked
// call is marked so it never parks, the live park's call ends its park, and it
// reports whether any matched. Every outstanding call with the ID is cancelled,
// because the client names a call by its ID alone.
func (t *browserMCPTakeover) cancelled(conn *browserMCPConn, params json.RawMessage) bool {
	if t == nil {
		return false
	}
	var cancel struct {
		RequestID json.RawMessage `json:"requestId"`
	}
	if json.Unmarshal(params, &cancel) != nil || len(cancel.RequestID) == 0 {
		return false
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	matched := false
	for _, call := range t.calls {
		if call.conn == conn && browserMCPSameID(cancel.RequestID, call.id) {
			call.cancelled, matched = true, true
		}
	}
	if p := t.park; p != nil && p.call.conn == conn && browserMCPSameID(cancel.RequestID, p.call.id) {
		t.finishLocked(p, browserMCPTakeoverClient)
		matched = true
	}
	return matched
}
