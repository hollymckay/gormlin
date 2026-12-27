//go:build linux

package cef

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"testing"
	"time"
)

// A page's checked create or get reaches only the proven helper as one exact request and resolves only from its intact ok answer; every other end is one NotAllowedError in the calling context.
func TestWebAuthnHelperExchange(t *testing.T) {
	// Class 4: a retry reaches a fresh connection after the page drops its first prompt.
	t.Run("abort and reconnect", func(t *testing.T) {
		requests, closed := make(chan bool, 3), make(chan bool, 3)
		fake := newWebAuthnHelperFake(t, func(p *webAuthnHelperPeer) {
			_, ok := p.packet()
			requests <- ok
			closed <- p.closedUnsent()
		})
		f := webAuthnHelperHook(t, fake.client(webAuthnWait))
		for id := 1; id <= 3; id++ {
			if id != 2 {
				f.request(7, webAuthnPayload(id, "get", "google.com", webAuthnChallenge))
			}
			if !webAuthnWithin(t, requests) {
				t.Fatal("missing helper packet")
			}
			want := "page_aborted"
			if id == 1 {
				want = "document_lost"
				f.event("Runtime.executionContextDestroyed", map[string]any{"executionContextId": 7})
				f.context(7, "unique-next", "root", true)
				f.request(7, webAuthnPayload(2, "get", "google.com", webAuthnChallenge))
			} else {
				f.abort(7, id)
			}
			if o := f.outcome(); o.Cause != want {
				t.Fatalf("connection %d abort: %s", id, o.Cause)
			}
			if !webAuthnWithin(t, closed) {
				t.Fatal("abort did not close without another packet")
			}
		}
	})
	const socketKey, userKey = "GORMLIN_PASSKEY_HELPER_SOCKET", "GORMLIN_PASSKEY_HELPER_USER"
	for _, tc := range []struct {
		name            string
		env             map[string]string
		socket, account string
	}{
		{"defaults", nil, "@gormlin-passkey-helper/hook", "gormlin-passkey-helper"},
		{"pair", map[string]string{socketKey: "@x", userKey: "fixture"}, "@x", "fixture"},
		{"socket only", map[string]string{socketKey: "@x"}, "", ""},
		{"account only", map[string]string{userKey: "fixture"}, "", ""},
		{"empty socket", map[string]string{socketKey: "", userKey: "fixture"}, "", ""},
		{"empty account", map[string]string{socketKey: "@x", userKey: ""}, "", ""},
		{"filesystem", map[string]string{socketKey: "x", userKey: "fixture"}, "", ""},
		{"bare prefix", map[string]string{socketKey: "@", userKey: "fixture"}, "", ""},
	} {
		t.Run("address "+tc.name, func(t *testing.T) {
			lookup := func(k string) (string, bool) { v, ok := tc.env[k]; return v, ok }
			socket, account, ok := webAuthnHelperAddress(lookup)
			if ok != (tc.socket != "") || socket != tc.socket || account != tc.account {
				t.Fatal("helper address did not select or reject the pair together")
			}
			if !ok {
				if _, err := newWebAuthnHelper(lookup).Ceremony(t.Context(), WebAuthnRequest{}); err != webAuthnFault("helper_unresolved") {
					t.Fatal("invalid address did not refuse the ceremony as unresolved")
				}
			}
		})
	}
	webAuthnCeremonies(t, func(t *testing.T, ceremony string) {
		sent, after := make(chan []byte, 1), make(chan bool, 1)
		reply := webAuthnJSON(t, webAuthnHelperOK(ceremony))
		fake := newWebAuthnHelperFake(t, func(p *webAuthnHelperPeer) {
			packet, ok := p.packet()
			sent <- packet
			if ok {
				_, _ = p.conn.Write(reply)
				after <- p.closedUnsent()
			}
		})
		f := webAuthnHelperHook(t, fake.client(webAuthnHelperExchangeMax))
		payload := webAuthnPayload(1, ceremony, "google.com", webAuthnChallenge)
		f.request(7, payload)
		if o := f.outcome(); o.Outcome != "delivered" {
			t.Fatalf("outcome %+v, want delivered", o)
		}
		var request map[string]any
		d := json.NewDecoder(bytes.NewReader(webAuthnWithin(t, sent)))
		d.UseNumber()
		if err := d.Decode(&request); err != nil {
			t.Fatal(err)
		}
		clientData := webAuthnClientData("webauthn."+ceremony, webAuthnChallenge, webAuthnGoogleOrigin)
		hash := sha256.Sum256(clientData)
		timeout, _ := request["timeout_ms"].(json.Number).Int64()
		if len(request) != 6 || request["type"] != "webauthn."+ceremony || request["rp_id"] != "google.com" ||
			request["origin"] != webAuthnGoogleOrigin || request["client_data_hash"] != base64.RawURLEncoding.EncodeToString(hash[:]) ||
			timeout < 299000 || timeout > 300000 {
			t.Fatalf("request %v, want the six keys of the checked ceremony within the 300 s cap", request)
		}
		if got, want := webAuthnJSON(t, request["options"]), webAuthnJSON(t, payload["options"]); !bytes.Equal(got, want) {
			t.Fatalf("options %s, want the page's %s", got, want)
		}
		if !webAuthnWithin(t, after) {
			t.Fatal("the client sent a second packet or held the connection after the answer")
		}
		answered := f.dt.answered()
		if len(answered) != 1 || len(f.dt.settles) != 1 || len(answered[0].target) != 1 || answered[0].target["uniqueContextId"] != "unique-7" {
			t.Fatal("want one successful settlement only in the calling context")
		}
		b64 := base64.RawURLEncoding.EncodeToString
		credential := answered[0].record["credential"].(map[string]any)
		response := credential["response"].(map[string]any)
		key, want := "signature", b64([]byte{0x30, 0x44})
		if ceremony == "create" {
			key, want = "attestationObject", b64([]byte{0xa3, 0x63, 0x66, 0x6d, 0x74})
		}
		if credential["id"] != b64([]byte("fixture-credential")) || response["clientDataJSON"] != b64(clientData) || response[key] != want {
			t.Fatalf("credential %v, want the helper's answer with the hook's client data", credential)
		}
	})

	t.Run("wrong uid and oversized request send nothing", func(t *testing.T) {
		unsent := make(chan bool, 1)
		fake := newWebAuthnHelperFake(t, func(p *webAuthnHelperPeer) { unsent <- p.closedUnsent() })
		request := WebAuthnRequest{Type: "webauthn.get", RPID: "google.com", Origin: webAuthnGoogleOrigin, Options: json.RawMessage(`{}`)}
		wrong := newWebAuthnHelperClient(fake.name, uint32(os.Getuid())+1, webAuthnHelperExchangeMax)
		if _, err := wrong.Ceremony(context.Background(), request); !errors.Is(err, ErrWebAuthn) || err != webAuthnFault("helper_unproven") {
			t.Fatalf("wrong uid: %v, want ErrWebAuthn", err)
		}
		if !webAuthnWithin(t, unsent) {
			t.Fatal("wrong uid: the request reached a listener of another uid")
		}
		request.Options = json.RawMessage(`"` + strings.Repeat("a", webAuthnHelperRequestMax) + `"`)
		if _, err := fake.client(webAuthnHelperExchangeMax).Ceremony(context.Background(), request); !errors.Is(err, ErrWebAuthn) || err != webAuthnFault("helper_send_failed") {
			t.Fatalf("oversized: %v, want ErrWebAuthn", err)
		}
		if n := fake.accepted.Load(); n != 1 {
			t.Fatalf("connections %d, want only the wrong-uid one", n)
		}
	})

	t.Run("expiry during decoding returns no answer", func(t *testing.T) {
		fake := newWebAuthnHelperFake(t, func(p *webAuthnHelperPeer) {
			if _, ok := p.packet(); ok {
				_, _ = p.conn.Write(webAuthnJSON(t, webAuthnHelperOK("get")))
			}
		})
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		webAuthnHelperDecoded = cancel
		t.Cleanup(func() { webAuthnHelperDecoded = func() {} })
		request := WebAuthnRequest{Type: "webauthn.get", RPID: "google.com", Origin: webAuthnGoogleOrigin, Options: json.RawMessage(`{}`)}
		if _, err := fake.client(webAuthnHelperExchangeMax).Ceremony(ctx, request); !errors.Is(err, ErrWebAuthn) || err != webAuthnFault("helper_closed") {
			t.Fatalf("context ended while the answer was decoded: %v, want ErrWebAuthn", err)
		}
	})

	t.Run("missing listener", func(t *testing.T) {
		f := webAuthnHelperHook(t, newWebAuthnHelperClient("@gormlin-webauthn-test/none", uint32(os.Getuid()), webAuthnHelperExchangeMax))
		f.request(7, webAuthnPayload(1, "get", "google.com", webAuthnChallenge))
		f.wantOneRefusal("helper_unreachable")
	})

	b64 := base64.RawURLEncoding.EncodeToString
	ok := string(webAuthnJSON(t, webAuthnHelperOK("get")))
	for _, c := range []struct{ name, reply string }{
		{"denied", `{"outcome":"denied","message":"The phone declined the sign-in"}`},
		{"busy", `{"outcome":"busy","message":"Another sign-in"}`},
		{"cancelled", `{"outcome":"cancelled","message":"private reply"}`},
		{"expired", `{"outcome":"expired","message":"private reply"}`},
		{"failed", `{"outcome":"failed","message":"private reply"}`},
		{"invalid", `{"outcome":"invalid","message":"private reply"}`},
		{"unknown", `{"outcome":"private reply","message":"private reply"}`},
		{"missing message", `{"outcome":"busy"}`},
		{"early close", ""},
		{"duplicate outcome", `{"outcome":"denied","outcome":"ok","credential":` + string(webAuthnJSON(t, webAuthnHelperOK("get")["credential"])) + `}`},
		{"trailing bytes", ok + ` {}`},
		{"line break in base64", strings.Replace(ok, `"signature":"MEQ"`, `"signature":"ME\r\nQ"`, 1)},
		{"padded base64", strings.Replace(ok, `"`+b64(make([]byte, 37))+`"`, `"`+base64.URLEncoding.EncodeToString(make([]byte, 37))+`"`, 1)},
		{"go field spelling", strings.Replace(ok, `"credential_id"`, `"CredentialID"`, 1)},
		{"extra key", strings.Replace(ok, `"signature"`, `"attestation_object":"AA","signature"`, 1)},
		{"null signature", strings.Replace(ok, `"signature":"MEQ"`, `"signature":null`, 1)},
		{"truncated", ok[:len(ok)-1]},
		{"oversized valid prefix", strings.Replace(ok, `"`+b64([]byte("fixture-user"))+`"`, `"`+strings.Repeat("A", webAuthnHelperReplyMax)+`"`, 1)},
	} {
		t.Run(c.name, func(t *testing.T) {
			wrote := make(chan error, 1)
			fake := newWebAuthnHelperFake(t, func(p *webAuthnHelperPeer) {
				var err error
				if _, ok := p.packet(); ok && c.reply != "" {
					_, err = p.conn.Write([]byte(c.reply))
				}
				wrote <- err
			})
			f := webAuthnHelperHook(t, fake.client(webAuthnHelperExchangeMax))
			f.request(7, webAuthnPayload(1, "get", "google.com", webAuthnChallenge))
			want := "helper_reply_malformed"
			switch c.name {
			case "busy", "denied", "cancelled", "expired", "failed", "invalid":
				want = "helper_" + c.name
			}
			f.wantOneRefusal(want)
			// A reply the fake could not send would make the case an early close instead.
			if err := webAuthnWithin(t, wrote); err != nil {
				t.Fatalf("the fake helper's reply was not sent: %v", err)
			}
		})
	}

	t.Run("silent peer meets the exchange cap", func(t *testing.T) {
		sent, closed := make(chan []byte, 1), make(chan bool, 1)
		fake := newWebAuthnHelperFake(t, func(p *webAuthnHelperPeer) {
			packet, _ := p.packet()
			sent <- packet
			closed <- p.closedUnsent()
		})
		// The client's own cap, not the hook's 10 min default, ends the exchange, so the refusal lands inside the outcome wait while the wire budget stays the ceremony's.
		f := webAuthnHelperHook(t, fake.client(250*time.Millisecond))
		start := time.Now()
		f.request(7, webAuthnPayload(1, "get", "google.com", webAuthnChallenge))
		f.wantOneRefusal("helper_timeout")
		if elapsed := time.Since(start); elapsed < 250*time.Millisecond {
			t.Fatalf("refused after %v, before the exchange cap", elapsed)
		}
		var request struct {
			TimeoutMS int64 `json:"timeout_ms"`
		}
		if json.Unmarshal(webAuthnWithin(t, sent), &request) != nil || request.TimeoutMS < 299000 || request.TimeoutMS > 300000 {
			t.Fatalf("timeout_ms %d, want the ceremony's 300 s budget, unchanged by the client's exchange cap", request.TimeoutMS)
		}
		if !webAuthnWithin(t, closed) {
			t.Fatal("the client did not close the connection at its deadline")
		}
	})

	t.Run("cancellation closes the connection", func(t *testing.T) {
		received, closed := make(chan struct{}), make(chan bool, 1)
		fake := newWebAuthnHelperFake(t, func(p *webAuthnHelperPeer) {
			if _, ok := p.packet(); ok {
				close(received)
				closed <- p.closedUnsent()
			}
		})
		f := webAuthnHelperHook(t, fake.client(webAuthnHelperExchangeMax))
		f.request(7, webAuthnPayload(1, "create", "google.com", webAuthnChallenge))
		select {
		case <-received:
		case <-time.After(webAuthnWait):
			t.Fatal("the helper got no request within the wait")
		}
		f.hook.stop()
		f.wantOneRefusal("helper_closed")
		if !webAuthnWithin(t, closed) {
			t.Fatal("cancellation left the helper's connection open")
		}
	})
}
