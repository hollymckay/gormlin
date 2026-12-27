//go:build unix

package main

// browser_mcp_takeover_test.go covers stdio takeover.

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"testing"

	browsertools "github.com/jeffpierce/gormlin/internal/tools/browser"
)

// Class 4: callers see only usable actions and get alternatives for unavailable ones.
// The agent's explicit request_takeover parks its stdio call
// until the operator's trusted hand-back; the operator alone gets the ticket
// URL through one URL elicitation, accepting the form neither admits nor
// resumes, and the gate and mark still apply after the hand-back.
func TestBrowserTakeoverStdio(t *testing.T) {
	// Class 6: a link holds only the requesting tab and exposes neither capability.
	t.Run("tab target", func(t *testing.T) {
		n, pool := newReadableFakeHeadlessPool(t)
		logs := captureTakeoverLogs(t)
		pool.log = slog.Default()
		a := newFakeMCPClient(t, pool)
		a.tab = a.openTab(t)
		b := a.openTab(t)
		r := newTakeoverMCPRig(t)
		c, e := r.parkTab(t, a, b)
		if e.target != (takeoverTarget{session: string(a.session.id), tab: "tab-1"}) {
			t.Fatal("link did not name the requesting session and tab label")
		}
		const navigate = `{"action":"navigate","url":"https://fixture.test/","tab_id":"`
		c.call(t, 2, navigate+b+`"}`)
		if result := c.result(t, 2); result.IsError || !strings.Contains(result.Content[0].Text, `"title":"page3"`) {
			t.Fatal("the other tab did not navigate")
		}
		page, err := a.session.takeoverPage(e.target)
		if err != nil || page.host != (fakeHeadlessPage{n.creation(1)}) {
			t.Fatal("lens did not resolve the requesting page")
		}
		for _, target := range []takeoverTarget{{"other", "tab-1"}, {e.target.session, "tab-3"}} {
			if _, err := a.session.takeoverPage(target); err == nil {
				t.Fatal("unknown target resolved")
			}
		}
		c.call(t, 3, navigate+a.tab+`"}`)
		requireRefusal(t, c.result(t, 3), errBrowserMCPOperator.Error())
		c.call(t, 4, `{"action":"close_tab","tab_id":"`+a.tab+`"}`)
		requireRefusal(t, c.result(t, 4), errBrowserMCPOperator.Error())
		c.call(t, 5, `{"action":"read_page","tab_id":"`+a.tab+`"}`)
		if result := c.result(t, 5); !readSucceeded(result.Content[0].Text, result.IsError) {
			t.Fatal("operator hold blocked a read")
		}
		c.call(t, 6, `{"action":"request_takeover","reason":"again","tab_id":"`+b+`"}`)
		requireRefusal(t, c.result(t, 6), errBrowserMCPTakeoverBusy.Error())
		c.answer(t, e.requestID, "cancel")
		requireTakeoverRequired(t, c.result(t, 1))
		c.call(t, 7, navigate+a.tab+`"}`)
		if c.result(t, 7).IsError {
			t.Fatal("ended park retained control")
		}
		if text := logs.String(); !strings.Contains(text, "headless tab opened") || strings.Contains(text, a.tab) || strings.Contains(text, b) {
			t.Fatal("the logs are empty or carry a tab capability")
		}
	})
	window := browsertools.FamilyDefinition()
	if strings.Contains(window.Description, "request_takeover") || bytes.Contains(window.InputSchema, []byte("request_takeover")) || bytes.Contains(window.InputSchema, []byte(`"reason"`)) || window.Name != "browser" {
		t.Error("windowed browser advertises an unwired tool or action")
	}
	logs := captureTakeoverLogs(t)
	r := newTakeoverMCPRig(t)
	s := r.session("ses-a", "tab-a")
	s.server.image = &browserMCPImage{wiring: &browserMCPImageWiring{}}
	c := s.connect(t)
	c.initialize(t, browserMCPURLElicitationProtocol, takeoverMCPURLCapable)

	c.send(t, `{"jsonrpc":"2.0","id":2,"method":"tools/list"}`)
	var listed struct {
		Tools []browserMCPTool `json:"tools"`
	}
	if err := json.Unmarshal(c.reply(t, "2").Result, &listed); err != nil || len(listed.Tools) != 2 ||
		listed.Tools[1].Name != "generate_image" || !strings.Contains(listed.Tools[0].Description, "request_takeover") ||
		!bytes.Contains(listed.Tools[0].InputSchema, []byte(`"request_takeover"`)) || !bytes.Contains(listed.Tools[0].InputSchema, []byte(`"reason"`)) {
		t.Fatalf("tools/list of %d tools (%v) does not advertise request_takeover with reason", len(listed.Tools), err)
	}

	page := listed.Tools[0]
	var schema struct {
		Properties map[string]struct{ Enum []string }
	}
	if err := json.Unmarshal(page.InputSchema, &schema); err != nil {
		t.Fatal(err)
	}
	actions := schema.Properties["action"].Enum
	for _, action := range []string{"list_tabs", "switch_tab", "handle_dialog", "read_accessibility_tree", "audit_accessibility", "measure_contrast", "home"} {
		if slices.Contains(actions, action) {
			t.Fatalf("tools/list enum offers unavailable action %q", action)
		}
		if strings.Contains(page.Description, action) || bytes.Contains(page.InputSchema, []byte(action)) {
			t.Errorf("tools/list describes unavailable action %q", action)
		}
	}
	for _, action := range []string{"navigate", "read_page", "screenshot", "new_tab", "close_tab"} {
		if !slices.Contains(actions, action) {
			t.Errorf("tools/list omits %q", action)
		}
	}
	if _, ok := schema.Properties["tab_id"]; !ok {
		t.Fatal("tools/list omits tab_id")
	}
	for i, action := range []string{"switch_tab", "list_tabs"} {
		c.call(t, 16+i, fmt.Sprintf(`{"action":%q}`, action))
		result := c.result(t, 16+i)
		requireRefusal(t, result, fmt.Sprintf(`browser: action %q is not available; use one of`, action))
		requireRefusal(t, result, `"navigate"`)
	}

	// Missing, blank and multiline reasons, a denied target check, a mismatched target and an unrelated action never park.
	for i, arguments := range []string{`{"action":"request_takeover"}`, `{"action":"request_takeover","reason":"  "}`,
		`{"action":"request_takeover","reason":"sign in\nthen click"}`} {
		c.call(t, 10+i, arguments)
		requireRefusal(t, c.result(t, 10+i), "reason")
	}
	s.deny.Store(true)
	c.call(t, 13, `{"action":"request_takeover","reason":"sign in"}`)
	requireRefusal(t, c.result(t, 13), "target check denied")
	s.deny.Store(false)
	c.call(t, 14, `{"action":"request_takeover","reason":"sign in","tab_id":"tab-other"}`)
	requireRefusal(t, c.result(t, 14), "active tab only")
	c.call(t, 15, `{"action":"evaluate","script":"document.title"}`)
	if result := c.result(t, 15); result.IsError {
		t.Fatalf("evaluate: %s", result.shape())
	}
	r.noHandover(t, "refused requests and an unrelated action")

	// The call parks: a pending handover neither mints nor elicits, and no tool reply precedes settlement.
	c.call(t, 3, `{"action":"request_takeover","reason":"the site asks for a sign-in"}`)
	h := r.handover(t)
	if h.park.target != s.target {
		t.Fatalf("park target %+v, want the connection's session and active tab %+v", h.park.target, s.target)
	}
	c.ping(t, 4)
	if stats := r.l.stats(); stats.tickets != 0 {
		t.Fatalf("a pending handover minted %d tickets", stats.tickets)
	}
	h.reply <- nil
	e := c.elicitation(t, r)
	if e.target != s.target {
		t.Fatalf("ticket target %+v, want %+v", e.target, s.target)
	}

	// The client's form acceptance grants nothing and resumes nothing.
	c.answer(t, e.requestID, "accept")
	c.ping(t, 5)
	if stats := r.l.stats(); stats.viewer || r.ticketState(e.ticket) != takeoverTicketTarget {
		t.Fatalf("after acceptance: viewer %v, ticket %q; want no viewer and the park live", stats.viewer, r.ticketState(e.ticket))
	}

	// The operator's ticket admits only for the bound target.
	if _, err := r.l.admit(r.admission(takeoverTarget{session: "ses-b", tab: s.target.tab}, e.ticket)); err == nil {
		t.Fatal("the ticket admitted another session")
	}
	viewer, err := r.l.admit(r.admission(s.target, e.ticket))
	if err != nil {
		t.Fatalf("the operator's admission: %v", err)
	}
	r.l.endViewer(viewer)

	// Trusted hand-back completes the exact form, then answers without replay.
	close(h.back)
	complete := c.next(t)
	var completed struct {
		ElicitationID string `json:"elicitationId"`
	}
	if complete.Method != "notifications/elicitation/complete" || json.Unmarshal(complete.Params, &completed) != nil || completed.ElicitationID != e.elicitationID {
		t.Fatalf("next line is %q with elicitationId match %v, want the completion of the outstanding form", complete.Method, completed.ElicitationID == e.elicitationID)
	}
	if result := c.result(t, 3); result.IsError || len(result.Content) != 1 || result.Content[0].Text != browsertools.TakeoverHandedBack {
		t.Fatalf("hand-back result %s, want one %s item", result.shape(), browsertools.TakeoverHandedBack)
	}
	if state := r.ticketState(e.ticket); !takeoverTicketDead(state) {
		t.Fatalf("ticket after hand-back: %q", state)
	}

	// The person's mark keeps its not-done receipt after a hand-back.
	h, e2 := c.park(t, r, 6)
	s.gate.markOperator("mouse_click")
	close(h.back)
	c.next(t) // completion, checked above
	if result := c.result(t, 6); !result.IsError || !strings.Contains(result.Content[0].Text, browsertools.CodeOperatorTookOver) {
		t.Fatalf("marked hand-back result %s, want the operator_took_over receipt", result.shape())
	}

	// The browser gate still refuses input while the operator holds the browser.
	s.gate.enterOperator()
	c.call(t, 7, `{"action":"click_selector","selector":"#go"}`)
	requireRefusal(t, c.result(t, 7), errBrowserMCPOperator.Error())
	s.gate.returnToAgent()

	// A matched cancel answers exactly takeover_required, invalidates the ticket and frees the park.
	h, e3 := c.park(t, r, 8)
	c.answer(t, e3.requestID, "cancel")
	requireTakeoverRequired(t, c.result(t, 8))
	waitParkEnded(t, h.park)
	if state := r.ticketState(e3.ticket); !takeoverTicketDead(state) {
		t.Fatalf("ticket after cancel: %q", state)
	}

	// A failed handover mints and elicits nothing; ended parks' tickets stay counted until a mint sweeps them.
	minted := r.l.stats().tickets
	c.call(t, 9, `{"action":"request_takeover","reason":"sign in"}`)
	h = r.handover(t)
	h.reply <- errors.New("fixture: handover failed")
	requireTakeoverRequired(t, c.result(t, 9))
	if stats := r.l.stats(); stats.tickets != minted {
		t.Fatalf("a failed handover minted: %d tickets, had %d", stats.tickets, minted)
	}
	c.secretFree(t, r, logs, e.ticket, e2.ticket, e3.ticket)

	// Without 2025-11-25 and elicitation.url, or without a handover, nothing parks and ordinary tools still answer.
	for i, negotiation := range []struct{ protocol, capabilities string }{
		{"2025-06-18", takeoverMCPURLCapable}, {browserMCPURLElicitationProtocol, `{"elicitation":{"form":{}}}`},
		{browserMCPURLElicitationProtocol, `{"Elicitation":{"url":{}}}`}, {browserMCPURLElicitationProtocol, `{"elicitation":{"URL":{}}}`},
	} {
		other := r.session(fmt.Sprintf("ses-r%d", i), "tab-r").connect(t)
		other.initialize(t, negotiation.protocol, negotiation.capabilities)
		other.call(t, 1, `{"action":"request_takeover","reason":"sign in"}`)
		requireRefusal(t, other.result(t, 1), errBrowserMCPTakeoverNoURL.Error())
		other.call(t, 2, `{"action":"evaluate","script":"document.title"}`)
		if result := other.result(t, 2); result.IsError {
			t.Fatalf("evaluate without URL elicitation: %s", result.shape())
		}
	}
	absent := &takeoverMCPSession{server: browserMCPResultServer(nil, nil, (&browsertools.Family{}).Dispatch)}
	bare := absent.connect(t)
	bare.initialize(t, browserMCPURLElicitationProtocol, takeoverMCPURLCapable)
	bare.send(t, `{"jsonrpc":"2.0","id":2,"method":"tools/list"}`)
	unwired := browsertools.OnePageDefinition(false, false)
	if err := json.Unmarshal(bare.reply(t, "2").Result, &listed); err != nil || len(listed.Tools) != 1 ||
		listed.Tools[0].Name != unwired.Name || listed.Tools[0].Description != unwired.Description || !bytes.Equal(listed.Tools[0].InputSchema, unwired.InputSchema) {
		t.Error("unwired server must offer only one-page actions without takeover")
	}
	bare.call(t, 1, `{"action":"request_takeover","reason":"sign in"}`)
	requireRefusal(t, bare.result(t, 1), `browser: action "request_takeover" is not available; use one of`)
	r.noHandover(t, "connections without URL elicitation or a handover")
	if stats := r.l.stats(); stats.tickets != minted {
		t.Fatalf("refused connections minted: %d tickets, had %d", stats.tickets, minted)
	}
}
