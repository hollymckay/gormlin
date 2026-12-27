package main

// browser_mcp_webauthn_fixture_test.go covers page helper fixtures.

import (
	"context"
	"fmt"
	"sync"
	"testing"

	cef "github.com/jeffpierce/gormlin/internal/browser/cef"
)

// Production pages need a helper to publish with the checking hook.
func TestHeadlessWebAuthnHelper(t *testing.T) {
	if headlessWebAuthnHelper() == nil {
		t.Fatal("headlessWebAuthnHelper returned nil, so no agent page gets the WebAuthn hook")
	}
}

// webAuthnPagesURL is the requested document; its first script calls navigator.credentials.get for google.com.
const webAuthnPagesURL = "https://accounts.google.com/v3/signin/challenge/pk/presend"

// webAuthnPages is the browser side of TestHeadlessWebAuthnPages: a page
// issues its one get when it loads webAuthnPagesURL, and only a page whose
// hook was attached before that load hands the get to the helper, because a
// document's past call cannot be intercepted by a later hook.
type webAuthnPages struct {
	mu      sync.Mutex
	order   map[string][]string // each page's create, attach, navigate and ready, in the order they ran
	hooked  map[string]cef.WebAuthnHelper
	observe map[string]func(cef.WebAuthnOutcome)
	asked   map[string]int // the helper's requests, by page
	closed  map[string]int // each page's hook closes
}

func webAuthnPageName(c headlessCreation) string {
	if o, ok := c.(observedCreation); ok {
		c = o.fakeHeadlessCreation
	}
	return fmt.Sprintf("page%d", c.(*fakeHeadlessCreation).serial)
}

func (w *webAuthnPages) record(page, event string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.order[page] = append(w.order[page], event)
}

// load is a page created at or navigated to url (verb): the requested document's get reaches the helper only through an attached hook.
func (w *webAuthnPages) load(ctx context.Context, page, verb, url string) {
	w.record(page, verb+" "+url)
	w.mu.Lock()
	helper := w.hooked[page]
	w.mu.Unlock()
	if url == webAuthnPagesURL && helper != nil {
		_, _ = helper.Ceremony(ctx, cef.WebAuthnRequest{Type: "webauthn.get", RPID: "google.com", Origin: page})
	}
}

// Ceremony is the fake helper; the request's Origin names the page that asked.
func (w *webAuthnPages) Ceremony(_ context.Context, r cef.WebAuthnRequest) (cef.WebAuthnAnswer, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.asked[r.Origin]++
	return cef.WebAuthnAnswer{}, nil
}

// webAuthnCloser is the recording hook the fake opener returns.
type webAuthnCloser struct {
	pages *webAuthnPages
	page  string
}

func (c webAuthnCloser) Close(context.Context) {
	c.pages.mu.Lock()
	defer c.pages.mu.Unlock()
	c.pages.closed[c.page]++
}
