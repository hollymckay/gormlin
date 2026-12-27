package main

// browser_mcp_webauthn_test.go covers per-page authentication.

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"log/slog"
	"slices"
	"strings"
	"testing"

	cef "github.com/jeffpierce/gormlin/internal/browser/cef"
	"github.com/jeffpierce/gormlin/internal/diag"
	"github.com/jeffpierce/gormlin/internal/seam"
)

// Neither publication path may expose an unhooked page when a dependency is missing.
func TestHeadlessWebAuthnPagesRefuse(t *testing.T) {
	for _, missing := range []string{"helper", "opener"} {
		for _, target := range []string{"lease", "sibling"} {
			t.Run(missing+"/"+target, func(t *testing.T) {
				native, pool, _ := newSiblingPool(t, false)
				var parent *headlessLease
				var call context.Context
				if target == "sibling" {
					var disconnect context.CancelFunc
					parent, call, disconnect = openSession(t, native, pool)
					defer disconnect()
				}
				if missing == "helper" {
					pool.webAuthnHelper = func() cef.WebAuthnHelper { return nil }
				} else {
					pool.webauthn = headlessWebAuthnOpener
				}
				ctx, cancel := bounded()
				defer cancel()
				var err error
				if parent == nil {
					lease, e := pool.reserve(seam.NewOpaqueID(), ctx)
					if e != nil {
						t.Fatal(e)
					}
					_, err = pool.waitLease(ctx, lease)
				} else {
					sib, e := pool.openSibling(call, parent, nil, webAuthnPagesURL)
					if e != nil {
						t.Fatal(e)
					}
					_, err = pool.waitSibling(ctx, sib)
				}
				if err == nil || !strings.Contains(err.Error(), "WebAuthn") {
					t.Errorf("publication without %s: %v, want WebAuthn refusal", missing, err)
				}
			})
		}
	}
}

func recordWebAuthnPages(pool *headlessBrowsers) *webAuthnPages {
	pages := &webAuthnPages{order: map[string][]string{}, hooked: map[string]cef.WebAuthnHelper{},
		observe: map[string]func(cef.WebAuthnOutcome){}, asked: map[string]int{}, closed: map[string]int{}}
	pool.webAuthnHelper = func() cef.WebAuthnHelper { return pages }
	pool.webauthn = func(c headlessCreation) (headlessWebAuthnOpen, bool) {
		page := webAuthnPageName(c)
		return func(_ context.Context, helper cef.WebAuthnHelper, observe func(cef.WebAuthnOutcome)) (headlessWebAuthnHook, error) {
			pages.record(page, "attach")
			pages.mu.Lock()
			pages.hooked[page] = helper
			pages.observe[page] = observe
			pages.mu.Unlock()
			return webAuthnCloser{pages, page}, nil
		}, true
	}
	return pages
}

// Class 6: each first get reaches the helper once and refused addresses never load.
func TestHeadlessWebAuthnPages(t *testing.T) {
	native, pool, _ := newSiblingPool(t, false)
	var logs lockedBuffer
	handler := diag.New(slog.NewJSONHandler(&logs, nil))
	handler.HoldBelowFloor(diag.DefaultBootHoldLimit)
	pool.log = slog.New(handler)
	pages := recordWebAuthnPages(pool)
	open := pool.open
	pool.open = func(ctx context.Context, url string) headlessCreation {
		c := open(ctx, url)
		pages.load(ctx, webAuthnPageName(c), "create", url)
		return c
	}
	sibling := pool.sibling
	pool.sibling = blankSibling(func(ctx context.Context, parent headlessCreation, url string) headlessCreation {
		c := sibling(ctx, parent, url)
		pages.load(ctx, webAuthnPageName(c), "create", url)
		return c
	})
	pool.navigate = func(ctx context.Context, c headlessCreation, _ cef.AgentCreationObservation, url string) error {
		pages.load(ctx, webAuthnPageName(c), "navigate", url)
		return nil
	}
	page := pool.page
	pool.page = func(c headlessCreation, o cef.AgentCreationObservation, owner seam.OpaqueID) headlessPage {
		name := webAuthnPageName(c)
		published := page(c, o, owner)
		navigate := published.navigation
		published.navigation = func(ctx context.Context, action, url string) seam.BrowserNavigationReceipt {
			pages.load(ctx, name, "navigate", url)
			return navigate(ctx, action, url)
		}
		return published
	}

	lease, call, disconnect := openSession(t, native, pool)
	// The surface starts pumping before attachment; readiness is what the caller observes after waitLease.
	pages.record(webAuthnPageName(lease.creation), "ready")
	if r := lease.family.Navigation(call, "navigate", webAuthnPagesURL); r.Outcome != "issued" {
		t.Fatalf("first page navigation %+v, want issued", r)
	}
	sib, err := pool.openSibling(call, lease, nil, webAuthnPagesURL)
	if err != nil {
		t.Fatalf("sibling refused: %v", err)
	}
	ctx, cancel := bounded()
	defer cancel()
	if _, err := pool.waitSibling(ctx, sib); err != nil {
		t.Fatalf("sibling did not publish: %v", err)
	}
	pages.record(webAuthnPageName(sib.creation), "ready")
	checkReceipts := func(want ...string) {
		t.Helper()
		checkWebAuthnReceipts(t, logs.String(), want...)
	}
	checkReceipts("lease attached", "sibling attached")
	pages.mu.Lock()
	first, second := pages.observe["page1"], pages.observe["page2"]
	pages.mu.Unlock()
	const origin = "https://accounts.google.com"
	first(cef.WebAuthnOutcome{Outcome: "installed", Origin: origin})
	first(cef.WebAuthnOutcome{Outcome: "entered", Origin: origin, Type: "webauthn.get"})
	first(cef.WebAuthnOutcome{Type: "webauthn.get", Outcome: "parked", Stage: "entry", Cause: "conditional_parked"})
	first(cef.WebAuthnOutcome{Type: "webauthn.get", Outcome: "asked", Stage: "helper"})
	first(cef.WebAuthnOutcome{Type: "webauthn.get", Outcome: "answered", Stage: "helper"})
	first(cef.WebAuthnOutcome{Type: "webauthn.get", Outcome: "delivered", Stage: "resolution"})
	second(cef.WebAuthnOutcome{Type: "webauthn.get", Outcome: "refused", Stage: "resolution", Cause: "delivery_failed"})
	checkReceipts("lease attached", "sibling attached", "installed "+origin, "webauthn.get entered "+origin,
		"webauthn.get parked entry conditional_parked", "webauthn.get asked helper", "webauthn.get answered helper",
		"webauthn.get delivered resolution", "webauthn.get refused resolution delivery_failed")
	// The log must preserve fixed causes without adding any exchange data.
	for _, cause := range strings.Fields("helper_unresolved helper_unreachable helper_unproven helper_send_failed helper_budget_short helper_timeout helper_closed helper_reply_malformed helper_late helper_busy helper_denied helper_cancelled helper_expired helper_invalid helper_failed") {
		start := len(logs.String())
		first(cef.WebAuthnOutcome{Type: "webauthn.get", Outcome: "refused", Stage: "helper", Cause: cause})
		checkWebAuthnReceipts(t, logs.String()[start:], "webauthn.get refused helper "+cause)
	}
	b64 := base64.RawURLEncoding.EncodeToString
	for _, fragment := range []string{b64([]byte("sixteen-byte-challenge!")), b64([]byte("fixture-credential")), "MEQ", "private reply", "The phone declined", "Another sign-in"} {
		if strings.Contains(logs.String(), fragment) {
			t.Fatal("private exchange data in receipts")
		}
	}
	// Only the oversized refusal adds a count, never challenge fragments.
	for _, c := range []struct {
		value, cause string
		size         int
	}{
		{"", "challenge_empty", 0},
		{strings.Repeat("ZXJX", 16384) + "Zw", "challenge_too_long", 49153},
		{"ZXJXZw==", "challenge_base64_padded", 0},
		{"ZXJX+/ab", "challenge_base64_std_alphabet", 0},
		{"ZXJX!xab", "challenge_base64_invalid_char", 0},
		{"ZXJXZ", "challenge_base64_bad_length", 0},
		{"ZXJXZx", "challenge_base64_nonzero_tail", 0},
	} {
		start := len(logs.String())
		first(cef.WebAuthnOutcome{Type: "webauthn.get", Outcome: "refused", Stage: "entry", Cause: c.cause, ChallengeBytes: c.size})
		line := logs.String()[start:]
		for i := 4; i <= len(c.value); i++ {
			if strings.Contains(line, c.value[i-4:i]) {
				t.Fatal("challenge fragment in receipt")
			}
		}
		var fields map[string]any
		if json.Unmarshal([]byte(line), &fields) != nil || fields["cause"] != c.cause {
			t.Fatal("missing challenge refusal")
		}
		if n, ok := fields["challenge_bytes"]; ok != (c.size != 0) || ok && n != float64(c.size) {
			t.Errorf("%s: wrong challenge_bytes", c.cause)
		}
	}
	client := newFakeMCPClient(t, pool)
	if text, failed := client.raw(t, map[string]any{"action": "new_tab", "url": "file:///denied"}); !failed || !strings.Contains(text, "navigate") {
		t.Fatal("new_tab did not direct URL callers to navigate")
	}
	client.tab = client.openTab(t)
	pages.record(webAuthnPageName(native.creation(3)), "ready")
	if _, failed := client.call(t, map[string]any{"action": "navigate", "url": "file:///denied"}); !failed {
		t.Fatal("file URL admitted")
	}
	if _, failed := client.call(t, map[string]any{"action": "navigate", "url": webAuthnPagesURL}); failed {
		t.Fatal("tab navigation refused")
	}
	client.disconnect()
	if err := client.session.WaitRetired(ctx); err != nil {
		t.Fatal(err)
	}
	want := map[string][]string{
		// The first page is navigated by the agent's call, after ready.
		"page1": {"create about:blank", "attach", "ready", "navigate " + webAuthnPagesURL},
		"page2": {"create about:blank", "attach", "navigate " + webAuthnPagesURL, "ready"},
		"page4": {"create about:blank", "attach", "ready", "navigate " + webAuthnPagesURL},
	}
	pages.mu.Lock()
	for name, events := range want {
		if !slices.Equal(pages.order[name], events) || pages.asked[name] != 1 {
			t.Errorf("%s ran %q and asked the helper %d times; want %q and once", name, pages.order[name], pages.asked[name], events)
		}
	}
	pages.mu.Unlock()

	pool.closeSibling(sib)
	wantClosed(t, sib.released, "the sibling's retirement")
	disconnect()
	wantClosed(t, lease.released, "the first page's retirement")
	pages.mu.Lock()
	defer pages.mu.Unlock()
	if pages.closed["page1"] != 1 || pages.closed["page2"] != 1 {
		t.Fatalf("hook closes %v at retirement, want each page's hook closed once", pages.closed)
	}
}
