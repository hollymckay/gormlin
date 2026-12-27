package main

// browser_mcp_webauthn_close_test.go covers page helper shutdown.

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"testing/synctest"

	cef "github.com/jeffpierce/gormlin/internal/browser/cef"
	"github.com/jeffpierce/gormlin/internal/seam"
)

type pausedWebAuthnClose struct {
	start, resume chan struct{}
}

func (c pausedWebAuthnClose) Close(ctx context.Context) {
	close(c.start)
	select {
	case <-c.resume:
	case <-ctx.Done():
	}
}

// Disconnect cannot discard a page while failed publication is detaching its hook.
func TestHeadlessWebAuthnPagesJoinClose(t *testing.T) {
	for _, target := range []string{"lease", "sibling"} {
		t.Run(target, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				native, pool, _ := newSiblingPool(t, false)
				client, disconnect := context.WithCancel(context.Background())
				defer disconnect()
				var parent *headlessLease
				var call context.Context
				if target == "sibling" {
					parent, call, disconnect = openSession(t, native, pool)
					defer disconnect()
				}
				hook := pausedWebAuthnClose{make(chan struct{}), make(chan struct{})}
				pool.webauthn = func(headlessCreation) (headlessWebAuthnOpen, bool) {
					return func(context.Context, cef.WebAuthnHelper, func(cef.WebAuthnOutcome)) (headlessWebAuthnHook, error) {
						return hook, nil
					}, true
				}
				var abandoned, released <-chan struct{}
				if parent == nil {
					pool.passkeys = func(headlessCreation) (headlessPasskeyAttach, bool) {
						return func(context.Context, bool, []cef.Passkey) (headlessPasskeys, error) {
							return nil, context.Canceled
						}, true
					}
					lease, err := pool.reserve(seam.NewOpaqueID(), client)
					if err != nil {
						t.Fatal(err)
					}
					abandoned, released = lease.creation.(*fakeHeadlessCreation).abandoned, lease.released
				} else {
					pool.navigate = func(context.Context, headlessCreation, cef.AgentCreationObservation, string) error {
						return context.Canceled
					}
					sib, err := pool.openSibling(call, parent, nil, webAuthnPagesURL)
					if err != nil {
						t.Fatal(err)
					}
					abandoned, released = sib.creation.(observedCreation).abandoned, sib.released
				}
				wantClosed(t, hook.start, "hook close")
				disconnect()
				synctest.Wait()
				select {
				case <-abandoned:
					t.Error("page abandoned before hook close completed")
				default:
				}
				close(hook.resume)
				wantClosed(t, abandoned, "abandon after hook close")
				wantClosed(t, released, "page retirement")
			})
		})
	}
}

func checkWebAuthnReceipts(t *testing.T, logs string, want ...string) {
	t.Helper()
	var got []string
	for line := range strings.Lines(logs) {
		var r struct {
			Msg, Module, Role, Outcome, Ceremony, Stage, Cause string
			Origin                                             string
			Receipt                                            bool
		}
		if err := json.Unmarshal([]byte(line), &r); err != nil {
			t.Fatal(err)
		}
		if r.Msg == "headless browser passkeys off" {
			t.Error("unrelated INFO passkeys receipt printed at default WARN")
		}
		if r.Msg != "headless browser webauthn" {
			continue
		}
		if !r.Receipt || r.Module != "browser" {
			t.Error("missing browser receipt attributes")
		}
		if r.Outcome == "attached" {
			got = append(got, r.Role+" attached")
		} else {
			got = append(got, strings.TrimSpace(strings.Join([]string{r.Ceremony, r.Outcome, r.Origin + r.Stage, r.Cause}, " ")))
		}
	}
	// The immediate about:blank callback can precede the opener's return and its attachment receipt.
	if len(got) >= 2 && got[0] == "refused entry interfaces_missing" && got[1] == "lease attached" {
		got[0], got[1] = got[1], got[0]
	}
	if len(got) >= 4 && got[2] == "refused entry interfaces_missing" && got[3] == "sibling attached" {
		got[2], got[3] = got[3], got[2]
	}
	if !slices.Equal(got, want) {
		t.Errorf("headless browser webauthn at default WARN: got %q, want %q", got, want)
	}
}
