package cef

// agent_webauthn_document_test.go covers document identity.

import (
	"sync"
	"testing"
	"testing/synctest"
	"time"
)

// Only the root frame's live default context of an https document gets an answer, and only while that document is unchanged.
func TestWebAuthnHookDocument(t *testing.T) {
	// Class 6: the caller cannot borrow the next document's origin for a signature.
	t.Run("borrowed origin", func(t *testing.T) {
		f := newWebAuthnFixture(t, "https://example.org")
		f.dt.setFrame("securityOrigin", webAuthnGoogleOrigin)
		f.request(7, webAuthnPayload(1, "get", "google.com", webAuthnChallenge))
		f.wantRefused("entry", "origin_changed", 0)
	})
	// Class 4: losing the document frees its prompt without settling in another document.
	for _, event := range []string{"Runtime.executionContextDestroyed", "Runtime.executionContextsCleared", "Page.frameNavigated"} {
		t.Run(event, func(t *testing.T) {
			f := newWebAuthnFixture(t, webAuthnGoogleOrigin)
			f.helper.held = make(chan struct{}, 2)
			f.helper.release = make(chan struct{})
			defer close(f.helper.release)
			get := webAuthnPayload(1, "get", "google.com", webAuthnChallenge)
			f.request(7, get)
			select {
			case <-f.helper.held:
			case <-time.After(webAuthnWait):
				t.Fatal("no first prompt")
			}
			first := f.helper.contexts[0]
			f.context(8, "unique-8", "child", true)
			f.event("Runtime.executionContextDestroyed", map[string]any{"executionContextId": 8})
			f.event("Page.frameNavigated", map[string]any{"frame": map[string]any{"id": "child", "parentId": "root", "loaderId": "loader-2"}})
			f.event("Page.frameNavigated", map[string]any{"frame": map[string]any{"id": "root", "loaderId": "loader-1"}})
			if first.Err() != nil {
				t.Fatal("unrelated context ended the prompt")
			}
			params := map[string]any{}
			if event == "Runtime.executionContextDestroyed" {
				params["executionContextId"] = 7
			} else if event == "Page.frameNavigated" {
				params["frame"] = map[string]any{"id": "root", "loaderId": "loader-2"}
				f.dt.setFrame("loaderId", "loader-2")
			}
			f.event(event, params)
			f.context(9, "unique-9", "root", true)
			f.request(9, get)
			if o := f.outcome(); o.Outcome != "refused" || o.Stage != "helper" || o.Cause != "document_lost" || first.Err() == nil {
				t.Fatalf("lost document: %s %s %s", o.Outcome, o.Stage, o.Cause)
			}
			select {
			case <-f.helper.held:
			case <-time.After(webAuthnWait):
				t.Fatal("no replacement prompt")
			}
			f.wantSettledOnlyTo("")
		})
	}
	// Class 4: the operator must not see delivery when the promise disappeared.
	t.Run("missing promise", func(t *testing.T) {
		f := newWebAuthnFixture(t, webAuthnGoogleOrigin)
		f.dt.missing = true
		f.request(7, webAuthnPayload(1, "get", "google.com", webAuthnChallenge))
		if o := f.outcome(); o.Outcome != "refused" || o.Cause != "delivery_failed" {
			t.Fatalf("missing promise: %s %s", o.Outcome, o.Cause)
		}
	})
	// Class 4: closing a hook before dispatch is not contention.
	t.Run("closed before dispatch", func(t *testing.T) {
		f := newWebAuthnFixture(t, webAuthnGoogleOrigin)
		var dispatch func()
		f.hook.spawn = func(run func()) { dispatch = run }
		f.request(7, webAuthnPayload(1, "get", "google.com", webAuthnChallenge))
		f.hook.stop()
		dispatch()
		f.wantRefused("entry", "helper_closed", 0)
	})
	// Class 4: an abort before dispatch must not prompt the user.
	t.Run("abort before dispatch", func(t *testing.T) {
		f := newWebAuthnFixture(t, webAuthnGoogleOrigin)
		var work []func()
		f.hook.spawn = func(run func()) { work = append(work, run) }
		f.request(7, webAuthnPayload(1, "get", "google.com", webAuthnChallenge))
		f.abort(7, 1)
		f.event("Runtime.executionContextsCleared", nil)
		for _, run := range work {
			run()
		}
		if o := f.outcome(); o.Cause != "page_aborted" || o.Stage != "entry" || o.Outcome != "refused" || len(f.helper.calls())+len(f.dt.settles) != 0 {
			t.Fatalf("abort before dispatch: %s, helper calls %d", o.Outcome, len(f.helper.calls()))
		}
	})
	// Classes 4 and 6: only the matching abort frees the slot for an immediate retry.
	t.Run("abort and retry", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			f := newWebAuthnFixture(t, webAuthnGoogleOrigin)
			f.helper.held, f.helper.release, f.helper.deaf = make(chan struct{}, 2), make(chan struct{}), true
			release := sync.OnceFunc(func() { close(f.helper.release) })
			defer release()
			get := func(id int) { f.request(7, webAuthnPayload(id, "get", "google.com", webAuthnChallenge)) }
			get(1)
			select {
			case <-f.helper.held:
			case <-time.After(webAuthnWait):
				t.Fatal("first get never reached helper")
			}
			first := f.helper.contexts[0]
			f.context(8, "unique-8", "child", true)
			f.abort(8, 1)
			if first.Err() != nil {
				t.Fatal("foreign abort cancelled first get")
			}
			get(2)
			if o := f.outcome(); first.Err() != nil || o.Cause != "busy" {
				t.Fatalf("foreign abort: retry %s, helper %v", o.Cause, first.Err())
			}
			f.abort(7, 2)
			if first.Err() != nil {
				t.Fatal("abort of refused request cancelled first get")
			}
			f.abort(7, 1)
			get(2)
			synctest.Wait()
			if first.Err() == nil || len(f.outcomes) != 0 || len(f.helper.calls()) != 1 {
				t.Fatal("retry did not wait for cancelled helper")
			}
			release()
			a, b := f.outcome(), f.outcome()
			if a.Outcome == "delivered" {
				a, b = b, a
			}
			if a.Outcome != "refused" || a.Stage != "helper" || a.Cause != "page_aborted" || b.Outcome != "delivered" || len(f.helper.calls()) != 2 {
				t.Fatalf("abort and retry: %+v %+v", a, b)
			}
			if len(f.dt.settles) != 2 || f.dt.settles[0].record["id"] != float64(2) || f.dt.settles[1].record["id"] != float64(2) {
				t.Fatal("settled an aborted request")
			}
		})
	})
	checkWebAuthnReceipts(t)
}
