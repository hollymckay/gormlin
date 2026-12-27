package main

// browser_mcp_session_attach_test.go covers page attachment and retry.

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	cef "github.com/jeffpierce/gormlin/internal/browser/cef"
	"github.com/jeffpierce/gormlin/internal/seam"
)

// Class 4: slow hooks on both pages leave the authenticator only the first page's remaining budget.
func TestBrowserMCPSlowPageAttach(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		_, pool := newFakeHeadlessPool(t)
		open := pool.webauthn
		pool.webauthn = func(c headlessCreation) (headlessWebAuthnOpen, bool) {
			next, ok := open(c)
			return func(ctx context.Context, helper cef.WebAuthnHelper, observe func(cef.WebAuthnOutcome)) (headlessWebAuthnHook, error) {
				select {
				case <-ctx.Done():
					return nil, ctx.Err()
				case <-time.After(3 * time.Second):
					return next(ctx, helper, observe)
				}
			}, ok
		}
		pool.passkeys = func(headlessCreation) (headlessPasskeyAttach, bool) {
			return func(ctx context.Context, _ bool, _ []cef.Passkey) (headlessPasskeys, error) {
				if deadline, ok := ctx.Deadline(); !ok || time.Until(deadline) != 7*time.Second {
					t.Error("authenticator did not share the hook deadline")
				}
				return nil, errHeadlessPasskeysOff
			}, true
		}
		client := newFakeMCPClient(t, pool)
		defer client.disconnect()
		start := time.Now()
		r := client.server.dispatch(t.Context(), json.RawMessage(`{"action":"new_tab"}`), false)
		if r.IsError || time.Since(start) != 6*time.Second {
			t.Fatal("two three-second hooks did not open a tab")
		}
		tabFromReply(t, r.Content[0].Text)
	})
}

// Class 6: owner exit and individual tab closure must interrupt an unfinished hook before abandonment.
func TestBrowserMCPAttachEnd(t *testing.T) {
	for _, role := range []string{"lease", "sibling"} {
		t.Run(role, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				native, pool := newFakeHeadlessPool(t)
				var logs lockedBuffer
				pool.log = slog.New(slog.NewTextHandler(&logs, nil))
				client, disconnect := context.WithCancel(t.Context())
				defer disconnect()
				var parent *headlessLease
				var call context.Context
				if role == "sibling" {
					parent, call, disconnect = openSession(t, native, pool)
					defer disconnect()
				}
				started := make(chan struct{})
				stop := make(chan struct{})
				defer close(stop)
				pool.webauthn = func(headlessCreation) (headlessWebAuthnOpen, bool) {
					return func(ctx context.Context, _ cef.WebAuthnHelper, _ func(cef.WebAuthnOutcome)) (headlessWebAuthnHook, error) {
						close(started)
						select {
						case <-ctx.Done():
							return nil, ctx.Err()
						case <-stop:
							return nil, context.Canceled
						}
					}, true
				}
				end := disconnect
				var released <-chan struct{}
				if parent == nil {
					l, err := pool.reserve(seam.NewOpaqueID(), client)
					if err != nil {
						t.Fatal(err)
					}
					released = l.released
				} else {
					sib, err := pool.openSibling(call, parent, nil, headlessBlankPage)
					if err != nil {
						t.Fatal(err)
					}
					end = func() { pool.closeSibling(sib) }
					released = sib.released
				}
				wantClosed(t, started, "hook admission")
				end()
				synctest.Wait()
				select {
				case <-released:
				default:
					t.Error("close waited for the hook deadline")
				}
				if !strings.Contains(logs.String(), "role="+role+" step=hook_install cause=cancelled") {
					t.Error("missing cancellation receipt")
				}
			})
		})
	}
}

// Class 4: a client sees why page startup failed and can retry on the same connection after retirement.
func TestBrowserMCPSessionPageStartRetry(t *testing.T) {
	synctest.Test(t, checkPageStartRetry)
}

func checkPageStartRetry(t *testing.T) {
	native, pool := newFakeHeadlessPool(t)
	var logs lockedBuffer
	pool.log = slog.New(slog.NewTextHandler(&logs, nil))
	native.manual = true
	pool.open = func(ctx context.Context, url string) headlessCreation {
		c := native.open(ctx, url).(*fakeHeadlessCreation)
		c.settle(nil)
		return c
	}
	open := pool.webauthn
	pool.webauthn = func(c headlessCreation) (headlessWebAuthnOpen, bool) {
		if c.(*fakeHeadlessCreation).serial == 1 {
			return func(context.Context, cef.WebAuthnHelper, func(cef.WebAuthnOutcome)) (headlessWebAuthnHook, error) {
				return nil, fmt.Errorf("engine-marker: %w", context.DeadlineExceeded)
			}, true
		}
		return open(c)
	}
	client := newFakeMCPClient(t, pool)
	defer func() {
		client.disconnect()
		for n, _ := native.counts(); n > 0; n-- {
			native.creation(n - 1).retire()
			native.creation(n - 1).exitPump()
		}
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := pool.WaitRetired(ctx); err != nil {
			t.Error(err)
		}
	}()

	const cause = "headless browser: open: the page's WebAuthn hook was not attached"
	if text, failed := client.evaluate(t, "read"); !failed || !strings.Contains(text, cause+"; this page is being closed and the next call opens a new one") || strings.Contains(text, "engine-marker") {
		t.Error("first call did not give only the hook failure and retry advice")
	}
	synctest.Wait()
	if log := logs.String(); strings.Contains(log, "engine-marker") || !strings.Contains(log, "role=lease step=hook_install cause=deadline") {
		t.Error("missing safe hook deadline receipt or leaked engine text")
	}
	start := time.Now()
	r := client.server.dispatch(t.Context(), json.RawMessage(`{"action":"new_tab"}`), false)
	if n, _ := native.counts(); n != 1 || time.Since(start) != 15*time.Second || !r.IsError || r.Content[0].Text != "the previous page is still closing; call new_tab again" {
		t.Error("unretired page did not give closing advice after 15 seconds without reserving")
	}
	results := make(chan string, 2)
	for range 2 {
		go func() {
			r := client.server.dispatch(t.Context(), json.RawMessage(`{"action":"new_tab"}`), false)
			results <- r.Content[0].Text
		}()
	}
	synctest.Wait()
	if n, _ := native.counts(); n != 1 || len(results) != 0 || !client.session.mu.TryLock() {
		t.Fatal("waiting calls returned, reserved or held the session lock before retirement")
	}
	client.session.mu.Unlock()
	native.creation(0).retire()
	synctest.Wait()
	if n, _ := native.counts(); n != 1 || len(results) != 0 {
		t.Fatal("replacement started before the failed worker's pump exited")
	}
	native.creation(0).exitPump()
	synctest.Wait()
	if n, _ := native.counts(); n != 4 || len(results) != 2 {
		t.Fatal("two callers did not share one replacement lease")
	}
	for range 2 {
		client.tab = tabFromReply(t, <-results)
		if text, failed := client.evaluate(t, "read"); failed || !strings.Contains(text, "page") {
			t.Fatal("replacement tab did not work")
		}
	}
	pool.mu.Lock()
	defer pool.mu.Unlock()
	if pool.chargedLocked() != 3 || pool.leases[client.session.id] == nil {
		t.Fatal("want one lease and two tabs for the connected client")
	}
}
