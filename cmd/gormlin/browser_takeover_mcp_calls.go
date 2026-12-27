package main

// browser_takeover_mcp_calls.go covers takeover call tracking.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"slices"
	"sync"
	"time"
)

const (
	// browserMCPTakeoverDeadline is the one fixed bound from park creation, armed before the call is published as parked; the client waits at most 60 s, and it stays under takeoverTicketTTL (5 min) so no ticket outlives its park.
	browserMCPTakeoverDeadline = 60 * time.Second
	// browserMCPConnMaxLines bounds the park lines queued while stdout is slow; a later one is dropped, which leaves the client's form to its own end.
	browserMCPConnMaxLines = 8
	// browserMCPTakeoverMessage is the fixed elicitation text; it names no URL, ticket, reason or credential.
	browserMCPTakeoverMessage = "The agent asked the operator to take over its browser. Open the link, enter the operator credential, and hand the browser back when done."
)

// Takeover refusals are fixed strings, so no model result carries a URL, ticket or credential.
var (
	errBrowserMCPTakeoverNoCall      = errors.New("takeover needs a browser tools/call on the stdio connection")
	errBrowserMCPTakeoverUnavailable = errors.New("no operator handover is available on this server, so no takeover can start")
	errBrowserMCPTakeoverNoURL       = errors.New("the client did not negotiate URL elicitation (protocol 2025-11-25 with elicitation.url), so no takeover can start")
	errBrowserMCPTakeoverBusy        = errors.New("a takeover is already pending on this session; it is not queued")
	// errBrowserMCPTakeoverCallCancelled never reaches the model: requestTakeover answers it as takeover_required.
	errBrowserMCPTakeoverCallCancelled = errors.New("the client cancelled the call, or its slot was released, before it parked")
)

// browserMCPCallSlot is the tools/call a browser dispatch belongs to; parked closes once when it parks, so the loop reads on.
type browserMCPCallSlot struct {
	id     json.RawMessage
	conn   *browserMCPConn
	parked chan struct{}
	// cancelled is set under the park lock by the client's cancel while the call is tracked; begin then refuses to park it.
	cancelled bool
	// retired is set under the park lock when the slot is released; begin then refuses it, because no loop waits on its park and no cancel can reach it.
	retired bool
}

type browserMCPCallSlotKey struct{}

// browserMCPAdvertisesURL reports a client capabilities object whose elicitation names url as an object; maps keep the keys exact, because struct decoding matches them case-insensitively.
func browserMCPAdvertisesURL(capabilities json.RawMessage) bool {
	var caps, elicitation map[string]json.RawMessage
	if json.Unmarshal(capabilities, &caps) != nil || json.Unmarshal(caps["elicitation"], &elicitation) != nil {
		return false
	}
	trimmed := bytes.TrimSpace(elicitation["url"])
	return len(trimmed) != 0 && trimmed[0] == '{'
}

// browserMCPSameID compares two JSON-RPC IDs as decoded: a string equals only the same string however it is escaped, and a number only the same number literal, since JSON numbers have no escapes.
func browserMCPSameID(a, b json.RawMessage) bool {
	ka, oka := browserMCPIDKey(a)
	kb, okb := browserMCPIDKey(b)
	return oka && okb && ka == kb
}

func browserMCPIDKey(raw json.RawMessage) (string, bool) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return "", false
	}
	switch first := trimmed[0]; {
	case first == '"':
		var decoded string
		if json.Unmarshal(trimmed, &decoded) != nil {
			return "", false
		}
		return "string:" + decoded, true
	case first == '-' || first >= '0' && first <= '9':
		var number json.Number
		if json.Unmarshal(trimmed, &number) != nil {
			return "", false
		}
		return "number:" + number.String(), true
	}
	return "", false
}

// browserMCPTakeoverPort is what a takeover needs outside this server.
// handover is the ordered operator handover for the exact park (gate closed, admitted
// reads drained within its bound, snapshots invalidated); its channel closes on
// the operator's trusted hand-back. nil, or an error, fails closed: no mint, no
// elicitation. after, when set, replaces the park deadline's timer.
type browserMCPTakeoverPort struct {
	listener *takeoverListener
	handover func(ctx context.Context, park *takeoverPark) (handBack <-chan struct{}, err error)
	after    func(time.Duration) (<-chan time.Time, func())
}

// browserMCPTakeover holds the server's one park and the tools/calls read but
// not yet answered or parked; mu orders a call's tracking, its cancel, its
// park's start, its elicitation, every event that ends it and the slot's release.
type browserMCPTakeover struct {
	port browserMCPTakeoverPort

	mu sync.Mutex
	// Calls stay cancellable from the reader's enqueue until refusal, answer or park.
	calls []*browserMCPCallSlot
	park  *browserMCPPark
}

// track registers a tools/call line with a valid ID as conn's pending call and
// returns its slot; any other line or a connection whose serve
// has returned gets nil, so nothing is tracked after forget.
func (t *browserMCPTakeover) track(conn *browserMCPConn, line []byte) *browserMCPCallSlot {
	if t == nil {
		return nil
	}
	var request browserMCPRequest
	if json.Unmarshal(line, &request) != nil || request.JSONRPC != "2.0" || request.Method == nil || *request.Method != "tools/call" {
		return nil
	}
	if _, ok := browserMCPIDKey(request.ID); !ok {
		return nil
	}
	slot := &browserMCPCallSlot{id: request.ID, conn: conn, parked: make(chan struct{})}
	t.mu.Lock()
	defer t.mu.Unlock()
	select {
	case <-conn.returned:
		return nil
	default:
	}
	t.calls = append(t.calls, slot)
	return slot
}

// release ends slot's tracking on refusal, answer or park and retires it, so a
// call goroutine that settle abandoned before begin never parks; a parked call
// already passed begin and stays cancellable through its park.
func (t *browserMCPTakeover) release(slot *browserMCPCallSlot) {
	if t == nil || slot == nil {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	slot.retired = true
	t.calls = slices.DeleteFunc(t.calls, func(c *browserMCPCallSlot) bool { return c == slot })
}

// forget drops every call still tracked for conn when its serve returns, including lines it never ran.
func (t *browserMCPTakeover) forget(conn *browserMCPConn) {
	if t == nil {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	t.calls = slices.DeleteFunc(t.calls, func(c *browserMCPCallSlot) bool { return c.conn == conn })
}
