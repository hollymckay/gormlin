package cef

// agent_webauthn_receipt_test.go covers authentication receipt checks.

import (
	"context"
	"strings"
	"testing"
	"time"
)

func checkWebAuthnReceipts(t *testing.T) {
	// Operators see only origins confirmed by the calling document's default context.
	t.Run("receipt origin", func(t *testing.T) {
		f := newWebAuthnFixture(t, webAuthnGoogleOrigin)
		f.context(8, "unique-8", "root", false)
		for _, c := range []struct {
			id     int
			marker string
			want   WebAuthnOutcome
		}{
			{7, "installed:https://evil.example", WebAuthnOutcome{Outcome: "installed"}},
			{7, "entered:get:https://evil.example", WebAuthnOutcome{Outcome: "entered", Type: "webauthn.get"}},
			{9, "installed:" + webAuthnGoogleOrigin, WebAuthnOutcome{Outcome: "installed"}},
			{8, "installed:" + webAuthnGoogleOrigin, WebAuthnOutcome{Outcome: "installed"}},
			{7, "installed:" + webAuthnGoogleOrigin, WebAuthnOutcome{Outcome: "installed", Origin: webAuthnGoogleOrigin}},
		} {
			f.event("Runtime.bindingCalled", map[string]any{"name": webAuthnBinding, "payload": c.marker, "executionContextId": c.id})
			if got := f.outcome(); got != c.want {
				t.Errorf("context %d marker %s: got %+v, want %+v", c.id, c.marker, got, c.want)
			}
		}
	})
	// Malformed markers must not put page data in operator receipts.
	t.Run("receipt privacy", func(t *testing.T) {
		f := newWebAuthnFixture(t, webAuthnGoogleOrigin)
		for _, marker := range []string{
			"installed:https://example.org/private", "entered:get:https://example.org?private",
			"entered:create:https://example.org#private", "installed:https://user@example.org",
			"installed:https://example.org:65536", "entered:other:https://example.org",
			"installed:https://" + strings.Repeat("x.", 150) + "org",
		} {
			f.event("Runtime.bindingCalled", map[string]any{"name": webAuthnBinding, "payload": marker, "executionContextId": 7})
			if f.outcome() != (WebAuthnOutcome{Outcome: "refused", Stage: "entry", Cause: "request_malformed"}) {
				t.Fatal("malformed marker did not yield only a fixed refusal")
			}
		}
	})
	webAuthnCeremonies(t, func(t *testing.T, ceremony string) {
		entry := []struct {
			name    string
			setup   func(f *webAuthnFixture)
			context any
			cause   string
			unique  string // the caller's unique context id recorded at arrival; empty means none, so no settle may be sent
		}{
			{"same-origin child frame", func(f *webAuthnFixture) { f.context(8, "unique-8", "child", true) }, 8, "subframe", "unique-8"},
			{"opaque root", func(f *webAuthnFixture) { f.dt.setFrame("securityOrigin", "null") }, 7, "origin_opaque", "unique-7"},
			{"http root", func(f *webAuthnFixture) { f.dt.setFrame("securityOrigin", "http://accounts.google.com") }, 7, "origin_not_https", "unique-7"},
			{"no calling context", func(*webAuthnFixture) {}, nil, "context_missing", ""},
			{"unreported calling context", func(*webAuthnFixture) {}, 9, "context_unknown", ""},
			{"no unique context id", func(f *webAuthnFixture) { f.context(8, "", "root", true) }, 8, "context_unique_missing", ""},
			{"no root frame identity", func(f *webAuthnFixture) { f.dt.setFrame("id", nil) }, 7, "root_missing", "unique-7"},
			{"no caller frame", func(f *webAuthnFixture) { f.context(8, "unique-8", "", true) }, 8, "frame_missing", "unique-8"},
			{"no default-context flag", func(f *webAuthnFixture) { f.context(8, "unique-8", "root", nil) }, 8, "context_not_default", "unique-8"},
			{"isolated world", func(f *webAuthnFixture) { f.context(8, "unique-8", "root", false) }, 8, "context_not_default", "unique-8"},
			{"no securityOrigin", func(f *webAuthnFixture) { f.dt.setFrame("securityOrigin", nil) }, 7, "origin_missing", "unique-7"},
			{"no loaderId", func(f *webAuthnFixture) { f.dt.setFrame("loaderId", nil) }, 7, "loader_missing", "unique-7"},
		}
		for _, c := range entry {
			t.Run("entry/"+c.name, func(t *testing.T) {
				f := newWebAuthnFixture(t, webAuthnGoogleOrigin)
				c.setup(f)
				if c.cause == "origin_opaque" || c.cause == "origin_not_https" || c.cause == "origin_missing" {
					f.origin, _ = f.dt.frame["securityOrigin"].(string)
					f.context(7, "unique-7", "root", true)
				}
				f.request(c.context, webAuthnPayload(1, ceremony, "google.com", webAuthnChallenge))
				f.wantRefused("entry", c.cause, 0)
				f.wantSettledOnlyTo(c.unique)
			})
		}
		// A request whose id is readable is the shim's pending promise and is settled; one with no readable id has none to settle.
		rpField := func(p map[string]any, v any) {
			if o := p["options"].(map[string]any); ceremony == "create" {
				o["rp"].(map[string]any)["id"] = v
			} else {
				o["rpId"] = v
			}
		}
		malformed := []struct {
			name   string
			edit   func(p map[string]any)
			unique string // as in entry
		}{
			{"an RP ID that is no string", func(p map[string]any) { rpField(p, 5) }, "unique-7"},
			{"a timeout that is a string", func(p map[string]any) { p["options"].(map[string]any)["timeout"] = "60000" }, "unique-7"},
			{"no readable id", func(p map[string]any) { p["id"] = "one" }, ""},
		}
		for _, c := range malformed {
			t.Run("malformed/"+c.name, func(t *testing.T) {
				f := newWebAuthnFixture(t, webAuthnGoogleOrigin)
				payload := webAuthnPayload(1, ceremony, "google.com", webAuthnChallenge)
				c.edit(payload)
				f.request(7, payload)
				f.wantRefused("entry", "request_malformed", 0)
				joined, cancel := context.WithTimeout(context.Background(), webAuthnWait)
				defer cancel()
				f.hook.wait(joined)
				if len(f.outcomes) != 0 {
					t.Fatalf("a second outcome %+v, want the request observed once", <-f.outcomes)
				}
				f.wantSettledOnlyTo(c.unique)
			})
		}
		destroy7 := func(f *webAuthnFixture) {
			f.event("Runtime.executionContextDestroyed", map[string]any{"executionContextId": 7, "executionContextUniqueId": "unique-7"})
		}
		arrival := []struct {
			name    string
			context int
			after   func(f *webAuthnFixture) // the context events the bridge delivers after the binding call and before the ceremony runs
			cause   string
			unique  string // as in entry
		}{
			{"the calling context is replaced before the ceremony runs", 7, func(f *webAuthnFixture) {
				destroy7(f)
				f.context(7, "unique-other", "root", true)
			}, "document_lost", ""},
			{"the calling context is destroyed before the ceremony runs", 7, destroy7, "document_lost", ""},
			{"an unreported calling context is first reported as the root default before the ceremony runs", 9, func(f *webAuthnFixture) {
				f.context(9, "unique-9", "root", true)
			}, "context_unknown", ""},
		}
		for _, c := range arrival {
			t.Run("arrival/"+c.name, func(t *testing.T) {
				f := newWebAuthnFixture(t, webAuthnGoogleOrigin)
				// The ceremony is held until the context events after its binding call have been handled, the order the bridge may deliver them in.
				queued := make(chan func(), 1)
				f.hook.spawn = func(run func()) { queued <- run }
				f.request(c.context, webAuthnPayload(1, ceremony, "google.com", webAuthnChallenge))
				c.after(f)
				select {
				case run := <-queued:
					run()
				default:
					t.Fatal("the binding call started no ceremony")
				}
				f.wantRefused("entry", c.cause, 0)
				f.wantSettledOnlyTo(c.unique)
			})
		}
		resolution := []struct {
			name   string
			change func(f *webAuthnFixture)
			cause  string
		}{
			{"none", func(*webAuthnFixture) {}, ""},
			{"only the origin", func(f *webAuthnFixture) { f.dt.setFrame("securityOrigin", "https://mail.google.com") }, "origin_changed"},
			{"only the loader", func(f *webAuthnFixture) { f.dt.setFrame("loaderId", "loader-2") }, "loader_changed"},
			{"only the root default context", func(f *webAuthnFixture) {
				f.event("Runtime.executionContextDestroyed", map[string]any{"executionContextId": 7, "executionContextUniqueId": "unique-7"})
				f.context(8, "unique-8", "root", true)
			}, "document_lost"},
			{"the securityOrigin disappears", func(f *webAuthnFixture) { f.dt.setFrame("securityOrigin", nil) }, "origin_changed"},
			{"the loaderId disappears", func(f *webAuthnFixture) { f.dt.setFrame("loaderId", nil) }, "loader_missing"},
			{"the root frame identity disappears", func(f *webAuthnFixture) { f.dt.setFrame("id", nil) }, "root_missing"},
		}
		for _, c := range resolution {
			t.Run("resolution/"+c.name, func(t *testing.T) {
				f := newWebAuthnFixture(t, webAuthnGoogleOrigin)
				f.helper.held, f.helper.release = make(chan struct{}, 1), make(chan struct{})
				f.request(7, webAuthnPayload(1, ceremony, "google.com", webAuthnChallenge))
				select {
				case <-f.helper.held:
				case <-time.After(webAuthnWait):
					t.Fatal("the helper was not asked within the wait")
				}
				c.change(f)
				close(f.helper.release)
				if c.cause == "document_lost" {
					f.wantRefused("helper", c.cause, 1)
					f.wantSettledOnlyTo("")
					return
				}
				if c.cause != "" {
					f.wantRefused("resolution", c.cause, 1)
					return
				}
				o, answered := f.outcome(), f.dt.answered()
				if o.Outcome != "delivered" || len(answered) != 1 || answered[0].target["uniqueContextId"] != "unique-7" || len(answered[0].target) != 1 {
					t.Fatalf("outcome %+v, answers %+v; want one answer to unique-7 only", o, answered)
				}
			})
		}
	})
}
