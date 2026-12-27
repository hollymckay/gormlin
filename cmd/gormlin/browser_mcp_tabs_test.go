package main

import (
	"context"
	"encoding/json"
	"log/slog"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

func (c *fakeMCPClient) gate() *browserMCPGate {
	c.session.mu.Lock()
	defer c.session.mu.Unlock()
	return &c.session.tabs[c.tab].gate
}

func tabFromReply(t *testing.T, text string) string {
	t.Helper()
	var r struct {
		ID string `json:"tab_id"`
	}
	if json.Unmarshal([]byte(text), &r) != nil || r.ID == "" {
		t.Fatal("new_tab returned no tab_id")
	}
	return r.ID
}

func (c *fakeMCPClient) openTab(t *testing.T) string {
	t.Helper()
	text, failed := c.raw(t, map[string]any{"action": "new_tab"})
	if failed {
		t.Fatal("new_tab refused")
	}
	return tabFromReply(t, text)
}

func checkSharedTabs(t *testing.T) {
	n, pool := newFakeHeadlessPool(t)
	var logs lockedBuffer
	pool.log = slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	previous := slog.Default()
	slog.SetDefault(pool.log)
	t.Cleanup(func() { slog.SetDefault(previous) })
	a := newFakeMCPClient(t, pool)
	if text, failed := a.raw(t, map[string]any{"action": "read_page"}); !failed || text != "tab_id is required: call new_tab first, then pass the tab_id it returns" {
		t.Fatal("missing id did not refuse with opening advice")
	}
	if count, _ := n.counts(); count != 0 {
		t.Fatal("missing id opened a page")
	}
	b := *a
	a.tab, b.tab = a.openTab(t), b.openTab(t)
	check := func(text string) {
		t.Helper()
		if strings.Contains(text, a.tab) || strings.Contains(text, b.tab) {
			t.Fatal("tab id escaped")
		}
	}
	for _, c := range []*fakeMCPClient{a, &b} {
		value := "alpha"
		if c == &b {
			value = "beta"
		}
		text, failed := c.evaluate(t, "key="+value)
		check(text)
		if failed {
			t.Fatal("tab write refused")
		}
	}
	for c, want := range map[*fakeMCPClient]string{a: "alpha", &b: "beta"} {
		text, failed := c.evaluate(t, "read")
		check(text)
		if failed || !strings.Contains(text, "key:"+want) {
			t.Fatal("tab read another page's state")
		}
	}
	n.creation(1).popups.Add(1)
	if _, failed := b.evaluate(t, "read"); failed {
		t.Fatal("other tab refused")
	}
	ctx, cancel := bounded()
	defer cancel()
	a.server.store, a.server.resolver = pool.objects, &fakeStoreResolver{}
	r := a.server.call(ctx, json.RawMessage(`{"action":"screenshot","tab_id":"`+a.tab+`"}`))
	const notice = "this page tried to open a new window, which this browser blocks; open its address with new_tab and navigate"
	if r.IsError || len(r.Content) < 2 || r.Content[len(r.Content)-1].Text != notice {
		t.Fatal("missing separate popup item on image")
	}
	for _, item := range r.Content {
		check(item.Text)
	}
	if _, failed := a.evaluate(t, "read"); failed {
		t.Fatal("read after popup failed")
	}
	if text, failed := b.call(t, map[string]any{"action": "close_tab"}); failed || text != "closed" {
		t.Fatal("close failed")
	}
	foreign := newFakeMCPClient(t, pool).openTab(t)
	for _, id := range []string{"guess", foreign, b.tab} {
		text, failed := a.raw(t, map[string]any{"action": "evaluate", "script": "read", "tab_id": id})
		check(text)
		if !failed || text != "no open tab has this tab_id: it was closed or the browser restarted; call new_tab" {
			t.Fatal("invalid id did not get uniform refusal")
		}
	}
	if n.creation(1).evaluations() != 3 || n.creation(2).evaluations() != 3 || n.creation(4).evaluations() != 0 {
		t.Fatal("invalid id reached a page")
	}
	check(logs.String())
}

// Class 6: idle, retired and disconnected pages cannot remain usable or escape the capacity bound.
func TestBrowserMCPTabsEnd(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		n, pool := newFakeHeadlessPool(t)
		c := newFakeMCPClient(t, pool)
		id := c.openTab(t)
		synctest.Wait()
		n.manual = true
		start := time.Now()
		result := c.server.dispatch(t.Context(), json.RawMessage(`{"action":"new_tab"}`), false)
		if time.Since(start) != 15*time.Second || !result.IsError || !strings.Contains(result.Content[0].Text, "15 seconds; call new_tab again") {
			t.Error("slow opening did not explain the 15 second limit and retry")
		}
		start = time.Now()
		result = c.server.dispatch(t.Context(), json.RawMessage(`{"action":"close_tab","tab_id":"`+id+`"}`), false)
		if time.Since(start) != 5*time.Second || result.IsError || result.Content[0].Text != "closing" {
			t.Error("unretired tab did not answer closing after 5 seconds")
		}
		c.disconnect()
		n.creation(2).settle(context.Canceled)
		for i := range 3 {
			n.creation(i).retire()
			n.creation(i).exitPump()
		}
	})
	synctest.Test(t, func(t *testing.T) {
		n, pool := newFakeHeadlessPool(t)
		c := newFakeMCPClient(t, pool)
		c.tab = c.openTab(t)
		crashed := c.openTab(t)
		for range 2 {
			c.openTab(t)
		}
		n.creation(2).retire()
		synctest.Wait()
		if text, failed := c.raw(t, map[string]any{"action": "read_page", "tab_id": crashed}); !failed || !strings.Contains(text, "close_tab then new_tab") {
			t.Fatal("crashed tab did not explain recovery")
		}
		if text, failed := c.raw(t, map[string]any{"action": "new_tab"}); !failed || text != "all 4 tabs of this browser are open or closing; close one you opened with close_tab, or retry later" {
			t.Fatal("fifth tab did not get capacity advice")
		}
		active := n.creation(1)
		active.inEvaluate = func(ctx context.Context) { <-ctx.Done() }
		ctx, cancel := context.WithTimeout(t.Context(), 16*time.Minute)
		defer cancel()
		go c.server.dispatch(ctx, json.RawMessage(`{"action":"evaluate","script":"read","tab_id":"`+c.tab+`"}`), false)
		synctest.Wait()
		<-time.After(15 * time.Minute)
		synctest.Wait()
		if active.evaluations() != 1 || active.abandons.Load() != 0 || n.creation(3).abandons.Load() != 1 || n.creation(4).abandons.Load() != 1 {
			t.Fatal("idle retirement did not spare only the running call")
		}
		if text, failed := c.call(t, map[string]any{"action": "close_tab"}); failed || text != "closed" {
			t.Fatal("running tab not closed")
		}
		synctest.Wait()
		if active.calls[0].ctx.Err() == nil {
			t.Fatal("close did not cancel call")
		}
		c.tab = c.openTab(t)
		c.openTab(t)
		lease := c.session.lease
		blocked := n.creation(5)
		blocked.inEvaluate = active.inEvaluate
		go c.server.dispatch(ctx, json.RawMessage(`{"action":"evaluate","script":"read","tab_id":"`+c.tab+`"}`), false)
		synctest.Wait()
		n.creation(0).retire()
		wantClosed(t, lease.released, "lease retirement")
		synctest.Wait()
		for _, i := range []int{5, 6} {
			if n.creation(i).abandons.Load() != 1 {
				t.Fatal("lease retirement left a sibling open")
			}
		}
		if blocked.evaluations() != 1 || blocked.calls[0].ctx.Err() == nil {
			t.Fatal("lease retirement left a tab call running")
		}
		c.openTab(t)
		c.openTab(t)
		c.disconnect()
		wait, stop := bounded()
		defer stop()
		if c.session.WaitRetired(wait) != nil || n.creation(8).abandons.Load() != 1 || n.creation(9).abandons.Load() != 1 {
			t.Fatal("disconnect did not join tabs")
		}
	})
}
