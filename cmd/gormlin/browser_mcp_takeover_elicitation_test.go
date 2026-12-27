//go:build unix

package main

// browser_mcp_takeover_elicitation_test.go covers handover response fixtures.

import (
	"bytes"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/url"
	"strings"
	"sync"
	"testing"
)

// takeoverMCPElicitation is one elicitation/create request as the client saw it.
type takeoverMCPElicitation struct {
	requestID, elicitationID, ticket string
	target                           takeoverTarget
}

func (c *takeoverMCPClient) elicitation(t *testing.T, r *takeoverMCPRig, excluded ...string) takeoverMCPElicitation {
	t.Helper()
	msg := c.next(t)
	var id string
	var params struct {
		Mode, Message, URL, ElicitationID string
	}
	if msg.Method != "elicitation/create" || json.Unmarshal(msg.ID, &id) != nil || id == "" || json.Unmarshal(msg.Params, &params) != nil {
		t.Fatalf("next line is method %q id %s, want an elicitation/create request with a string ID", msg.Method, msg.ID)
	}
	for _, id := range excluded {
		if strings.Contains(params.URL, id) {
			t.Fatal("takeover link disclosed a tab capability")
		}
	}
	link, err := url.Parse(params.URL)
	if params.Mode != "url" || params.Message != browserMCPTakeoverMessage || params.ElicitationID == "" || err != nil ||
		link.Scheme != "http" || link.Host != r.l.expectedHost || link.Path != takeoverPagePath {
		t.Fatalf("elicitation params mode %q, fixed message %v, elicitationId set %v, URL parsed %v; want URL mode with the fixed message, an elicitationId and the listener's prompt",
			params.Mode, params.Message == browserMCPTakeoverMessage, params.ElicitationID != "", err == nil)
	}
	query := link.Query()
	return takeoverMCPElicitation{requestID: id, elicitationID: params.ElicitationID, ticket: query.Get("ticket"),
		target: takeoverTarget{session: query.Get("session"), tab: query.Get("tab")}}
}

// park starts a takeover on id, answers its handover and reads its elicitation.
func (c *takeoverMCPClient) park(t *testing.T, r *takeoverMCPRig, id any) (*takeoverMCPHandover, takeoverMCPElicitation) {
	t.Helper()
	c.call(t, id, `{"action":"request_takeover","reason":"the site asks for a sign-in"}`)
	h := r.handover(t)
	h.reply <- nil
	e := c.elicitation(t, r)
	if e.target != h.park.target || r.ticketState(e.ticket) != takeoverTicketTarget {
		t.Fatalf("elicitation target %+v ticket state %q, want the live park's %+v", e.target, r.ticketState(e.ticket), h.park.target)
	}
	return h, e
}

func (c *takeoverMCPClient) answer(t *testing.T, requestID, action string) {
	t.Helper()
	c.send(t, fmt.Sprintf(`{"jsonrpc":"2.0","id":%q,"result":{"action":%q}}`, requestID, action))
}

// cancelNote reads the notification that cancels requestID.
func (c *takeoverMCPClient) cancelNote(t *testing.T, requestID string, reason ...string) {
	t.Helper()
	msg := c.next(t)
	var params struct {
		RequestID string `json:"requestId"`
		Reason    string `json:"reason"`
	}
	if msg.Method != "notifications/cancelled" || json.Unmarshal(msg.Params, &params) != nil || params.RequestID != requestID {
		t.Fatalf("next line is method %q with params of %d bytes, want the cancellation of %s", msg.Method, len(msg.Params), requestID)
	}
	if len(reason) != 0 && params.Reason != reason[0] {
		t.Fatal("form cancellation did not report the tab end")
	}
}

// secretFree fails when a line other than an elicitation/create request, or the logs, carry a URL, ticket or credential.
func (c *takeoverMCPClient) secretFree(t *testing.T, r *takeoverMCPRig, logs *takeoverLogBuffer, tickets ...string) {
	t.Helper()
	secrets := append([]string{r.l.expectedHost, takeoverTestCredential, "ticket="}, tickets...)
	c.mu.Lock()
	defer c.mu.Unlock()
	for i, line := range c.seen {
		if bytes.Contains(line, []byte(`"elicitation/create"`)) {
			continue
		}
		for j, s := range secrets {
			if s != "" && bytes.Contains(line, []byte(s)) {
				t.Fatalf("server line %d carries takeover secret %d", i, j)
			}
		}
	}
	text := logs.String()
	for _, s := range secrets {
		if s != "" && strings.Contains(text, s) {
			t.Fatal("the logs carry a takeover secret")
		}
	}
}

type takeoverLogBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *takeoverLogBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *takeoverLogBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// captureTakeoverLogs routes the process logger, which the family's receipts use, into a buffer until the test ends.
func captureTakeoverLogs(t *testing.T) *takeoverLogBuffer {
	previous := slog.Default()
	logs := &takeoverLogBuffer{}
	slog.SetDefault(slog.New(slog.NewTextHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug})))
	t.Cleanup(func() { slog.SetDefault(previous) })
	return logs
}

const takeoverMCPURLCapable = `{"elicitation":{"form":{},"url":{}}}`

// The fixed-tab fixture cannot exercise capability routing through the session.
func (r *takeoverMCPRig) parkTab(t *testing.T, a *fakeMCPClient, b string) (*takeoverMCPClient, takeoverMCPElicitation) {
	t.Helper()
	r.ready.Store(true)
	server := &browserMCPServer{session: string(a.session.id), takeover: &browserMCPTakeover{port: r.port()}}
	server.mountBrowser(a.session.Dispatch)
	c := (&takeoverMCPSession{server: server}).connect(t)
	c.initialize(t, browserMCPURLElicitationProtocol, takeoverMCPURLCapable)
	c.call(t, 1, `{"action":"request_takeover","reason":"sign in","tab_id":"`+a.tab+`"}`)
	return c, c.elicitation(t, r, a.tab, b)
}
