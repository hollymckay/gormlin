package cef

// agent_webauthn_test.go covers authentication hook policy.

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"
)

// webAuthnPayload is the shim's payload for one ceremony; rpID "" leaves the RP ID out.
func webAuthnPayload(id int, ceremony, rpID string, challenge []byte) map[string]any {
	options := map[string]any{"challenge": base64.RawURLEncoding.EncodeToString(challenge)}
	if ceremony == "create" {
		rp := map[string]any{"name": "Fixture"}
		if rpID != "" {
			rp["id"] = rpID
		}
		options["rp"] = rp
		options["user"] = map[string]any{"id": "dQ", "name": "u", "displayName": "U"}
		options["pubKeyCredParams"] = []any{map[string]any{"type": "public-key", "alg": -7}}
	} else if rpID != "" {
		options["rpId"] = rpID
	}
	return map[string]any{"id": id, "type": ceremony, "options": options}
}

var webAuthnChallenge = []byte("sixteen-byte-challenge!")

func webAuthnCeremonies(t *testing.T, run func(t *testing.T, ceremony string)) {
	for _, ceremony := range []string{"create", "get"} {
		t.Run(ceremony, func(t *testing.T) { run(t, ceremony) })
	}
}

func (f *webAuthnFixture) wantRefused(stage, cause string, helperCalls int) {
	f.t.Helper()
	o := f.outcome()
	if o.Outcome != "refused" || o.Stage != stage || o.Cause != cause {
		f.t.Fatalf("outcome %+v, want refused at %s for %s", o, stage, cause)
	}
	if got := len(f.helper.calls()); got != helperCalls {
		f.t.Fatalf("helper calls %d, want %d", got, helperCalls)
	}
	if got := f.dt.answered(); len(got) != 0 {
		f.t.Fatalf("an answer was delivered: %+v", got)
	}
}

// wantSettledOnlyTo fails unless a refusal sent exactly one NotAllowedError settle addressed by unique alone, and on any settle at all when unique is empty, because a numeric context id or another document's unique id can name a page that never made the request, and an unsettled request leaves the page waiting.
func (f *webAuthnFixture) wantSettledOnlyTo(unique string) {
	f.t.Helper()
	f.dt.mu.Lock()
	defer f.dt.mu.Unlock()
	if unique == "" && len(f.dt.settles) != 0 {
		f.t.Fatalf("settles %+v, want none without a recorded unique context id", f.dt.settles)
	}
	if unique != "" && len(f.dt.settles) != 1 {
		f.t.Fatalf("settles %+v, want one NotAllowedError to %q", f.dt.settles, unique)
	}
	for _, s := range f.dt.settles {
		got, _ := s.target["uniqueContextId"].(string)
		if len(s.target) != 1 || got != unique || s.record["ok"] != false || s.record["name"] != "NotAllowedError" {
			f.t.Fatalf("settle %+v, want one NotAllowedError by unique context id %q only", s, unique)
		}
	}
}

// Only google.com's ceremonies reach the helper; a page that is a valid RP for itself is still refused before any helper call.
func TestWebAuthnHookAllowlist(t *testing.T) {
	webAuthnCeremonies(t, func(t *testing.T, ceremony string) {
		for _, c := range []struct{ name, origin, rpID string }{
			{"unrelated RP named on its own host", "https://example.com", "example.com"},
			{"unrelated RP defaulted to its own host", "https://example.com", ""},
			{"google host defaults to itself, not google.com", webAuthnGoogleOrigin, ""},
		} {
			t.Run(c.name, func(t *testing.T) {
				f := newWebAuthnFixture(t, c.origin)
				f.request(7, webAuthnPayload(1, ceremony, c.rpID, webAuthnChallenge))
				f.wantRefused("entry", "rp_not_allowed", 0)
			})
		}
		t.Run("google.com from its subdomain is answered", func(t *testing.T) {
			f := newWebAuthnFixture(t, webAuthnGoogleOrigin)
			f.request(7, webAuthnPayload(1, ceremony, "google.com", webAuthnChallenge))
			if o := f.outcome(); o.Outcome != "delivered" || len(f.helper.calls()) != 1 || len(f.dt.answered()) != 1 {
				t.Fatalf("outcome %+v, helper calls %d, answers %d; want one delivered answer", o, len(f.helper.calls()), len(f.dt.answered()))
			}
		})
	})
}

// The RP ID must be the origin's host or a registrable label suffix of it within the public suffix list.
func TestWebAuthnHookRP(t *testing.T) {
	for _, c := range []struct {
		rpID, host string
		want       bool
	}{
		{"google.com", "google.com", true},
		{"google.com", "accounts.google.com", true},
		{"google.com", "a.b.google.com", true},
		{"accounts.google.com", "mail.google.com", false}, // sibling
		{"mail.google.com", "google.com", false},          // a subdomain is no suffix of its parent
		{"google.com", "notgoogle.com", false},            // partial label
		{"oogle.com", "google.com", false},                // partial label
		{"Google.com", "accounts.google.com", false},      // malformed: not lowercase
		{"google.com.", "accounts.google.com", false},     // malformed: trailing dot
		{"google.com", "accounts..google.com", false},     // malformed: empty label
		{"goo_gle.com", "goo_gle.com", false},             // malformed: no LDH label
		{"", "google.com", false},                         // malformed: empty
		{"8.8.8.8", "8.8.8.8", false},                     // an IP is no domain
		{"com", "google.com", false},                      // public suffix (ICANN)
		{"co.uk", "example.co.uk", false},                 // public suffix (ICANN, two labels)
		{"appspot.com", "evil.appspot.com", false},        // public suffix (private section)
		{"example.co.uk", "www.example.co.uk", true},
	} {
		if got := webAuthnRPValid(c.rpID, c.host); got != c.want {
			t.Errorf("webAuthnRPValid(%q, %q) = %v, want %v", c.rpID, c.host, got, c.want)
		}
	}
	webAuthnCeremonies(t, func(t *testing.T, ceremony string) {
		for _, c := range []struct {
			origin string
			want   bool
		}{{"https://google.com", true}, {webAuthnGoogleOrigin, true}, {"https://notgoogle.com", false}, {"https://google.com.evil.example", false}} {
			t.Run(c.origin, func(t *testing.T) {
				f := newWebAuthnFixture(t, c.origin)
				f.request(7, webAuthnPayload(1, ceremony, "google.com", webAuthnChallenge))
				if !c.want {
					f.wantRefused("entry", "rp_mismatch", 0)
					return
				}
				if o := f.outcome(); o.Outcome != "delivered" || len(f.helper.calls()) != 1 {
					t.Fatalf("outcome %+v, helper calls %d; want delivered once", o, len(f.helper.calls()))
				}
			})
		}
	})
}

// The page receives clientDataJSON built from the ceremony, its challenge and the browser's origin, and the helper signs exactly those bytes.
func TestWebAuthnHookClientData(t *testing.T) {
	// Helper faults identify the failed stage without exposing peer text.
	for _, cause := range strings.Fields("helper_unresolved helper_unreachable helper_unproven helper_send_failed helper_budget_short helper_timeout helper_closed helper_reply_malformed helper_late helper_busy helper_denied helper_cancelled helper_expired helper_invalid helper_failed") {
		t.Run(cause, func(t *testing.T) {
			f := newWebAuthnFixture(t, webAuthnGoogleOrigin)
			f.helper.fault = webAuthnFault(cause)
			f.request(7, webAuthnPayload(1, "get", "google.com", webAuthnChallenge))
			f.wantHelperFailure(cause)
		})
	}
	t.Run("untyped", func(t *testing.T) {
		f := newWebAuthnFixture(t, webAuthnGoogleOrigin)
		f.helper.fault = fmt.Errorf("private reply")
		f.request(7, webAuthnPayload(1, "get", "google.com", webAuthnChallenge))
		f.wantHelperFailure("helper_failed")
	})
	// Even a deaf authenticator cannot keep a page pending or settle twice.
	t.Run("deaf", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			f := newWebAuthnFixture(t, webAuthnGoogleOrigin)
			f.helper.deaf = true
			f.helper.held, f.helper.release = make(chan struct{}, 1), make(chan struct{})
			release := sync.OnceFunc(func() { close(f.helper.release) })
			defer release()
			payload := webAuthnPayload(1, "get", "google.com", webAuthnChallenge)
			payload["options"].(map[string]any)["timeout"] = 30000
			f.request(7, payload)
			synctest.Wait()
			if len(f.helper.calls()) != 1 {
				t.Fatal("helper not called")
			}
			<-time.After(webAuthnTimeoutMin + webAuthnCallTimeout)
			synctest.Wait()
			if len(f.outcomes) != 2 {
				t.Fatal("no timeout settlement at budget")
			}
			f.wantHelperFailure("helper_timeout")
			release()
			synctest.Wait()
			f.wantSettledOnlyTo("unique-7")
			if len(f.outcomes) != 0 {
				t.Fatal("late helper settled again")
			}
		})
	})
	t.Run("payload_dropped", func(t *testing.T) {
		f := newWebAuthnFixture(t, webAuthnGoogleOrigin)
		f.event("Runtime.bindingCalled", map[string]any{"name": webAuthnBinding, "payload": strings.Repeat("x", webAuthnPayloadMax+1)})
		ctx, cancel := context.WithTimeout(t.Context(), webAuthnWait)
		defer cancel()
		f.hook.wait(ctx)
		if len(f.outcomes) != 1 || f.receipt() != (WebAuthnOutcome{Outcome: "refused", Stage: "entry", Cause: "payload_dropped"}) {
			t.Fatal("missing drop receipt")
		}
		f.wantSettledOnlyTo("")
	})

	// Operators can distinguish refusals without receiving any challenge data.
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
		t.Run(c.cause, func(t *testing.T) {
			f := newWebAuthnFixture(t, webAuthnGoogleOrigin)
			payload := webAuthnPayload(1, "get", "google.com", nil)
			payload["options"].(map[string]any)["challenge"] = c.value
			// The JSON envelope exceeds the binding cap at the decoded boundary, so exercise ceremony directly.
			raw, err := json.Marshal(payload)
			if err != nil {
				t.Fatal(err)
			}
			id := 7
			caller := f.hook.contexts[id]
			f.hook.wg.Add(1)
			f.hook.ceremony(&id, &caller, string(raw), f.hook.register(&caller, string(raw)))
			o := f.outcome()
			text := fmt.Sprint(o)
			for i := 4; i <= len(c.value); i++ {
				if strings.Contains(text, c.value[i-4:i]) {
					t.Fatal("challenge fragment in outcome")
				}
			}
			if o != (WebAuthnOutcome{Type: "webauthn.get", Outcome: "refused", Stage: "entry", Cause: c.cause, ChallengeBytes: c.size}) || len(f.helper.calls()) != 0 {
				t.Fatalf("wrong refusal or helper called (generic challenge cause: %t)", o.Cause == "challenge")
			}
		})
	}
	webAuthnCeremonies(t, func(t *testing.T, ceremony string) {
		for i, challenge := range [][]byte{webAuthnChallenge, {0xfb, 0xff, 0xfe, 0x00, 0x01, 0x02, 0x03, 0x04, 0x05, 0x06, 0x07, 0x08, 0x09, 0x0a, 0x0b, 0x0c, 0xfa}} {
			f := newWebAuthnFixture(t, webAuthnGoogleOrigin)
			payload := webAuthnPayload(i+1, ceremony, "google.com", challenge)
			// The page's conflicting claims: its own origin and its own serialized client data.
			payload["origin"] = "https://evil.example"
			payload["clientDataJSON"] = base64.RawURLEncoding.EncodeToString([]byte(`{"type":"webauthn.get","origin":"https://evil.example"}`))
			payload["options"].(map[string]any)["origin"] = "https://evil.example"
			f.request(7, payload)
			if o := f.outcome(); o.Outcome != "delivered" {
				t.Fatalf("challenge %d: outcome %+v, want delivered", i, o)
			}
			answered := f.dt.answered()
			if len(answered) != 1 {
				t.Fatalf("challenge %d: answers %d, want 1", i, len(answered))
			}
			response := answered[0].record["credential"].(map[string]any)["response"].(map[string]any)
			clientData, err := base64.RawURLEncoding.DecodeString(response["clientDataJSON"].(string))
			if err != nil {
				t.Fatalf("challenge %d: clientDataJSON is no base64url: %v", i, err)
			}
			var got map[string]any
			if err := json.Unmarshal(clientData, &got); err != nil {
				t.Fatalf("challenge %d: clientDataJSON %q: %v", i, clientData, err)
			}
			want := map[string]any{"type": "webauthn." + ceremony, "challenge": base64.RawURLEncoding.EncodeToString(challenge),
				"origin": webAuthnGoogleOrigin, "crossOrigin": false}
			for k, v := range want {
				if got[k] != v {
					t.Errorf("challenge %d: clientData %s = %#v, want %#v (%s)", i, k, got[k], v, clientData)
				}
			}
			calls := f.helper.calls()
			if len(calls) != 1 || calls[0].ClientDataHash != sha256.Sum256(clientData) || calls[0].Origin != webAuthnGoogleOrigin ||
				calls[0].Type != "webauthn."+ceremony || calls[0].RPID != "google.com" {
				t.Fatalf("challenge %d: helper requests %+v; want one for google.com at %s over SHA-256 of the returned clientDataJSON", i, calls, webAuthnGoogleOrigin)
			}
		}
	})
}
