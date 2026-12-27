//go:build linux

package main

// browser_mcp_totp_action_rig_test.go covers authenticator session fixtures.

import (
	"context"
	"encoding/json"
	"log/slog"
	"strings"
	"testing"
	"time"

	cef "github.com/jeffpierce/gormlin/internal/browser/cef"
	"github.com/jeffpierce/gormlin/internal/seam"
)

// totpRig is one profile with the account A/x planted, its fake site and clock.
type totpRig struct {
	f     *profileFixture
	site  *totpFake
	clock *totpClock
	logs  *lockedBuffer
	pool  *headlessBrowsers

	native *fakeHeadlessNative
}

func newTOTPRig(t *testing.T) *totpRig {
	t.Helper()
	f := newTOTPFixture(t)
	claim, store := totpClaim(t, f, "alpha")
	if _, err := store.add(totpSite, totpURI(totpSeed, "A", "x", "")); err != nil {
		t.Fatal(err)
	}
	claim.close()
	return totpRigOn(t, f)
}

// totpRigOn is the rig over f's profiles as they are.
func totpRigOn(t *testing.T, f *profileFixture) *totpRig {
	t.Helper()
	r := &totpRig{f: f, site: &totpFake{origin: totpSite}, logs: &lockedBuffer{},
		clock: &totpClock{at: 30 * time.Second, drain: make(chan time.Time), draining: make(chan struct{}, 4),
			clicked: make(chan struct{}, 1), entered: make(chan struct{}, 1), asked: make(chan struct{}, 1),
			answered: make(chan struct{}, 1)}}
	r.site.clock = r.clock
	native, pool := f.nativePool(t)
	pool.log = slog.New(slog.NewTextHandler(r.logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	pool.page = func(c headlessCreation, o cef.AgentCreationObservation, owner seam.OpaqueID) headlessPage {
		page := native.page(c, o, owner)
		fake := totpPage{fakeHeadlessPage{c.(*fakeHeadlessCreation)}, r.site}
		page.host, page.dom = fake, fake
		page.navigation = func(ctx context.Context, action, url string) seam.BrowserNavigationReceipt {
			receipt := seam.BrowserNavigationReceipt{Action: action, RequestedURL: url, Outcome: "issued"}
			receipt.ObservedState.URL, receipt.ObservedState.Title = totpSite+"/?c="+totpShown, totpShown
			never := strings.HasSuffix(url, "/never")
			if never {
				r.clock.mu.Lock()
				r.clock.at += 5 * time.Second // the load wait's own bound
				r.clock.mu.Unlock()
			}
			r.clock.act(r.clock.clicked)
			if never {
				<-ctx.Done()
			}
			return receipt
		}
		return page
	}
	r.pool, r.native = pool, native
	return r
}

type totpConn struct {
	server *browserMCPServer
	view   *browserMCPTOTPView
	tab    string
	first  string // the whole reply to the first new_tab
	end    func()
}

// connect is one connection to profile as runBrowserMCP wires it, on the rig's clock, with one open tab.
func (r *totpRig) connect(t *testing.T, profile string) *totpConn {
	t.Helper()
	life, disconnect := context.WithCancel(context.Background())
	session := newBoundBrowserMCPSession(life, r.pool, totpBinding(t, profile))
	view := newBrowserMCPTOTPView(session)
	view.now, view.mono, view.after = r.clock.now, r.clock.mono, r.clock.after
	server := &browserMCPServer{bound: true, store: r.pool.objects, resolver: &fakeStoreResolver{}}
	server.mountBrowser(view.dispatch)
	server.notices = view.notices
	c := &totpConn{server: server, view: view, end: func() {
		disconnect()
		wait, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := session.WaitRetired(wait); err != nil {
			t.Errorf("the session did not retire: %v", err)
		}
	}}
	t.Cleanup(c.end)
	c.first, c.tab = c.opened(t)
	return c
}

func (c *totpConn) open(t *testing.T) string {
	t.Helper()
	_, tab := c.opened(t)
	return tab
}

func (c *totpConn) opened(t *testing.T) (reply, tab string) {
	t.Helper()
	r := c.server.call(t.Context(), json.RawMessage(`{"action":"new_tab"}`))
	if r.IsError {
		t.Fatalf("new_tab = %q", r.Content[0].Text)
	}
	for _, item := range r.Content {
		reply += item.Text + "\n"
	}
	return reply, tabFromReply(t, r.Content[0].Text)
}

// on runs one call on tab, bounded at 5 s; the text joins every content item, an image as "IMAGE".
func (c *totpConn) on(t *testing.T, tab, arguments string) (string, bool) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	arguments = strings.Replace(arguments, `{`, `{"tab_id":"`+tab+`",`, 1)
	r := c.server.call(ctx, json.RawMessage(arguments))
	var texts []string
	for _, item := range r.Content {
		if item.Type == "image" {
			item.Text = "IMAGE"
		}
		texts = append(texts, item.Text)
	}
	return strings.Join(texts, "\n"), r.IsError
}

func (c *totpConn) call(t *testing.T, arguments string) (string, bool) {
	t.Helper()
	return c.on(t, c.tab, arguments)
}

func (c *totpConn) filled(t *testing.T) {
	t.Helper()
	if text, isError := c.call(t, totpFill); isError || !strings.Contains(text, `"outcome":"placed"`) {
		t.Fatalf("fill_totp = %q (error %v), want placed", text, isError)
	}
}

func (c *totpConn) closed(t *testing.T) bool {
	t.Helper()
	text, _ := c.call(t, `{"action":"read_page"}`)
	return strings.Contains(text, totpClosed)
}

func totpClean(t *testing.T, way, text string) {
	t.Helper()
	for _, mark := range []string{"287082", "287 082", "287-082", "359152", totpSecret, "IMAGE"} {
		if strings.Contains(text, mark) {
			t.Errorf("%s carries %q: %q", way, mark, text)
		}
	}
}
