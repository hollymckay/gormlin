package main

// browser_mcp_session_test.go covers session isolation.

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"
)

// fakeMCPClient owns a stdio session, the server that stamps its calls and its disconnect.
type fakeMCPClient struct {
	tab        string
	session    *browserMCPSession
	server     *browserMCPServer
	disconnect context.CancelFunc
}

func newFakeMCPClient(t *testing.T, pool *headlessBrowsers) *fakeMCPClient {
	t.Helper()
	connection, disconnect := context.WithCancel(context.Background())
	t.Cleanup(disconnect)
	session := newBrowserMCPSession(connection, pool)
	server := &browserMCPServer{}
	server.mountBrowser(session.Dispatch)
	return &fakeMCPClient{session: session, server: server, disconnect: disconnect}
}

// evaluate runs one browser evaluate call, bounded at 5 s, and returns its one text and whether it is an MCP error.
func (c *fakeMCPClient) evaluate(t *testing.T, script string) (string, bool) {
	t.Helper()
	return c.call(t, map[string]any{"action": "evaluate", "script": script})
}

// Class 6: only a tab's holder may drive it, even on a shared connection.
func TestBrowserMCPSessionIsolation(t *testing.T) {
	t.Run("shared", checkSharedTabs)
	native, pool := newFakeHeadlessPool(t)
	first, second := newFakeMCPClient(t, pool), newFakeMCPClient(t, pool)

	for _, script := range []string{"page.secret=alpha", "profile.cookie=beta"} {
		if text, isError := first.evaluate(t, script); isError {
			t.Fatalf("first client's call A %q failed: %s", script, text)
		}
	}
	// A's operation has ended; B is a new operation of the same client.
	text, isError := first.evaluate(t, "read")
	if isError || !strings.Contains(text, "page2 ") || !strings.Contains(text, "page.secret:alpha") || !strings.Contains(text, "profile.cookie:beta") {
		t.Fatalf("first client's call B read %q (error %v), want page2 with the page and profile state call A wrote", text, isError)
	}
	if creations, pages := native.counts(); creations != 2 || pages != 2 {
		t.Fatalf("one client's three calls made %d creations and %d pages, want 2 and 2", creations, pages)
	}

	text, isError = second.evaluate(t, "read")
	if isError || !strings.Contains(text, "page4 ") || strings.Contains(text, "alpha") || strings.Contains(text, "beta") {
		t.Fatalf("second client read %q (error %v), want its own empty page4", text, isError)
	}
	// generate_image on a client whose composition gave it no image wiring is refused and leases no page.
	refused := second.server.generateImage(context.Background(), json.RawMessage(`{"prompt":"a lighthouse"}`))
	if creations, _ := native.counts(); !refused.IsError || len(refused.Content) != 1 || !strings.Contains(refused.Content[0].Text, "not enabled") || creations != 4 {
		t.Fatalf("generate_image without wiring = %+v with %d creations, want the not-enabled refusal and still 4", refused, creations)
	}

	first.disconnect()
	wait, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := first.session.WaitRetired(wait); err != nil {
		t.Fatalf("first client's session did not retire within 5 s of its disconnect: %v", err)
	}
	if got := native.creation(0).abandons.Load(); got != 1 {
		t.Fatalf("first client's page was abandoned %d times at disconnect, want 1", got)
	}
	if text, isError = first.evaluate(t, "read"); !isError || !strings.Contains(text, "disconnected") {
		t.Fatalf("a call after disconnect answered %q (error %v), want a refusal naming the disconnect", text, isError)
	}
	text, isError = second.evaluate(t, "read")
	if isError || !strings.Contains(text, "page4 ") {
		t.Fatalf("second client read %q (error %v) after the first disconnected, want its page4 still usable", text, isError)
	}
	if creations, _ := native.counts(); creations != 4 || native.creation(3).abandons.Load() != 0 {
		t.Fatalf("after the first client's disconnect: %d creations, second tab abandoned %d times; want 4 and 0",
			creations, native.creation(3).abandons.Load())
	}

	// A native retirement of the connected second client's published page, once joined, leaves that client one fresh in-memory page, never the closed one.
	if text, isError = second.call(t, map[string]any{"action": "navigate", "url": "https://example.test/before"}); isError || !strings.Contains(text, `"title":"page4"`) {
		t.Fatalf("second client's navigate before retirement answered %q (error %v), want issued on page4", text, isError)
	}
	if text, isError = second.evaluate(t, "page.note=gamma"); isError {
		t.Fatalf("second client's write before retirement failed: %s", text)
	}
	second.session.mu.Lock()
	retiring := second.session.lease
	second.session.mu.Unlock()
	native.creation(2).retire()
	select {
	case <-retiring.released:
	case <-time.After(5 * time.Second):
		t.Fatal("the retired page's reservation was not released within 5 s")
	}
	second.tab = ""
	if text, isError = second.call(t, map[string]any{"action": "navigate", "url": "https://example.test/after"}); isError || !strings.Contains(text, `"title":"page6"`) {
		t.Fatalf("second client's navigate after its page retired answered %q (error %v), want issued on a fresh page6", text, isError)
	}
	text, isError = second.evaluate(t, "read")
	if isError || !strings.Contains(text, "page6 ") || strings.Contains(text, "gamma") {
		t.Fatalf("second client read %q (error %v) after its page retired, want its fresh empty page6", text, isError)
	}
	if creations, pages := native.counts(); creations != 6 || pages != 6 || native.creation(3).abandons.Load() != 1 {
		t.Fatalf("after the retirement: %d creations, %d pages, retired page abandoned %d times; want 6, 6 and 1",
			creations, pages, native.creation(3).abandons.Load())
	}
	second.disconnect()
	if err := second.session.WaitRetired(wait); err != nil || native.creation(5).abandons.Load() != 1 {
		t.Fatalf("second client's replacement page: WaitRetired %v, abandoned %d times; want nil and 1", err, native.creation(5).abandons.Load())
	}
}
