//go:build linux

package main

// browser_mcp_passkey_rp_test.go covers relying party verification.

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
)

// passkeyRPPage is the fake relying party's page: each form completes by keyboard (Enter submits), and the status region announces the outcome.
const passkeyRPPage = `<!doctype html><html lang="en"><meta charset="utf-8"><title>Fake relying party</title>
<main><h1>Fake relying party</h1>
<form id="enrolForm"><label for="account">Account name</label> <input id="account" autocomplete="username"> <button type="submit">Create passkey</button></form>
<form id="signinForm"><label for="signinAccount">Account to sign in</label> <input id="signinAccount"> <button type="submit">Sign in with passkey</button></form>
<p id="status" role="status" aria-live="polite">idle</p></main>
<script>
const enc = b => btoa(String.fromCharCode(...new Uint8Array(b))).replace(/\+/g, '-').replace(/\//g, '_').replace(/=+$/, '');
const dec = s => Uint8Array.from(atob(s.replace(/-/g, '+').replace(/_/g, '/')), c => c.charCodeAt(0));
const say = t => { document.getElementById('status').textContent = t; };
const rpId = new URLSearchParams(location.search).get('rp') || location.hostname;
window.enterTrusted = 'none';
document.addEventListener('keydown', e => { if (e.key === 'Enter') window.enterTrusted = String(e.isTrusted); }, true);
document.getElementById('enrolForm').addEventListener('submit', async e => {
  e.preventDefault(); say('pending');
  try {
    const o = await (await fetch('/reg/options', {method: 'POST'})).json();
    const c = await navigator.credentials.create({publicKey: {challenge: dec(o.challenge), rp: {id: rpId, name: 'Fake RP'},
      user: {id: dec(o.user), name: document.getElementById('account').value || 'user', displayName: 'User'},
      pubKeyCredParams: [{type: 'public-key', alg: -7}], authenticatorSelection: {residentKey: 'required', userVerification: 'required'},
      attestation: 'none', timeout: 4000}});
    const r = await fetch('/reg/finish', {method: 'POST', body: JSON.stringify({id: c.id, clientData: enc(c.response.clientDataJSON), attestation: enc(c.response.attestationObject)})});
    say(r.ok ? 'enrolled' : 'enrol rejected');
  } catch (err) { say('enrol failed: ' + err.name); }
});
document.getElementById('signinForm').addEventListener('submit', async e => {
  e.preventDefault(); say('pending');
  try {
    const o = await (await fetch('/auth/options', {method: 'POST'})).json();
    const a = await navigator.credentials.get({publicKey: {challenge: dec(o.challenge), rpId: rpId, userVerification: 'required', timeout: 4000}});
    const r = await fetch('/auth/finish', {method: 'POST', body: JSON.stringify({id: a.id, clientData: enc(a.response.clientDataJSON),
      authData: enc(a.response.authenticatorData), signature: enc(a.response.signature)})});
    say(r.ok ? 'signed in' : 'sign-in rejected');
  } catch (err) { say('sign-in failed: ' + err.name); }
});
</script>`

// fakeRP is a loopback relying party on its own port that accepts an
// enrolment or a sign-in only after checking a fresh one-time challenge, the
// origin, the RP id hash, user presence and verification and, for a sign-in,
// the signature against the public key enrolled.
type fakeRP struct {
	mu         sync.Mutex
	challenges map[string]bool
	keys       map[string]*ecdsa.PublicKey
	rpOf       map[string]string
	accepted   []string
}

func newFakeRP(t *testing.T) (*fakeRP, string) {
	t.Helper()
	rp := &fakeRP{challenges: map[string]bool{}, keys: map[string]*ecdsa.PublicKey{}, rpOf: map[string]string{}}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	server := &httptest.Server{Listener: listener, Config: &http.Server{Handler: http.HandlerFunc(rp.serve)}}
	server.Start()
	t.Cleanup(server.Close)
	_, port, _ := net.SplitHostPort(listener.Addr().String())
	return rp, port
}

func (rp *fakeRP) challenge() string {
	c := make([]byte, 32)
	_, _ = rand.Read(c)
	s := base64.RawURLEncoding.EncodeToString(c)
	rp.mu.Lock()
	rp.challenges[s] = true
	rp.mu.Unlock()
	return s
}

func (rp *fakeRP) serve(w http.ResponseWriter, r *http.Request) {
	host, _, _ := net.SplitHostPort(r.Host)
	body, _ := io.ReadAll(io.LimitReader(r.Body, 64<<10))
	var err error
	switch r.URL.Path {
	case "/":
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = io.WriteString(w, passkeyRPPage)
		return
	case "/reg/options":
		_ = json.NewEncoder(w).Encode(map[string]string{"challenge": rp.challenge(), "user": base64.RawURLEncoding.EncodeToString([]byte("ada"))})
		return
	case "/auth/options":
		_ = json.NewEncoder(w).Encode(map[string]string{"challenge": rp.challenge()})
		return
	case "/reg/finish":
		err = rp.finishRegistration(host, r.Host, body)
	case "/auth/finish":
		err = rp.finishAssertion(host, r.Host, body)
	default:
		http.NotFound(w, r)
		return
	}
	if err != nil {
		http.Error(w, err.Error(), http.StatusForbidden)
	}
}

type rpClientData struct {
	Type, Challenge, Origin string
}

// clientData checks the ceremony type, takes the one-time challenge and checks the page's origin.
func (rp *fakeRP) clientData(raw []byte, kind, origin string) error {
	var c rpClientData
	if json.Unmarshal(raw, &c) != nil || c.Type != kind || c.Origin != "http://"+origin {
		return errors.New("client data type or origin mismatch")
	}
	rp.mu.Lock()
	defer rp.mu.Unlock()
	if !rp.challenges[c.Challenge] {
		return errors.New("challenge not fresh")
	}
	delete(rp.challenges, c.Challenge)
	return nil
}

// authFlags checks the RP id hash and that user presence and verification are both set.
func authFlags(authData []byte, host string) error {
	want := sha256.Sum256([]byte(host))
	if len(authData) < 37 || string(authData[:32]) != string(want[:]) {
		return errors.New("rp id hash mismatch")
	}
	if authData[32]&0x01 == 0 || authData[32]&0x04 == 0 {
		return errors.New("user presence or verification missing")
	}
	return nil
}

func (rp *fakeRP) finishRegistration(host, origin string, body []byte) error {
	var b struct{ ID, ClientData, Attestation string }
	if json.Unmarshal(body, &b) != nil {
		return errors.New("bad body")
	}
	clientData, _ := base64.RawURLEncoding.DecodeString(b.ClientData)
	attestation, _ := base64.RawURLEncoding.DecodeString(b.Attestation)
	if err := rp.clientData(clientData, "webauthn.create", origin); err != nil {
		return err
	}
	object, _, err := cborValue(attestation)
	m, _ := object.(map[any]any)
	authData, _ := m["authData"].([]byte)
	if err != nil || authFlags(authData, host) != nil || len(authData) < 55 || authData[32]&0x40 == 0 {
		return errors.New("attestation rejected")
	}
	n := int(binary.BigEndian.Uint16(authData[53:55]))
	if len(authData) < 55+n || base64.RawURLEncoding.EncodeToString(authData[55:55+n]) != b.ID {
		return errors.New("credential id mismatch")
	}
	cose, _, err := cborValue(authData[55+n:])
	key, _ := cose.(map[any]any)
	x, _ := key[int64(-2)].([]byte)
	y, _ := key[int64(-3)].([]byte)
	if err != nil || key[int64(3)] != int64(-7) || len(x) != 32 || len(y) != 32 {
		return errors.New("public key rejected")
	}
	rp.mu.Lock()
	defer rp.mu.Unlock()
	rp.keys[b.ID] = &ecdsa.PublicKey{Curve: elliptic.P256(), X: new(big.Int).SetBytes(x), Y: new(big.Int).SetBytes(y)}
	rp.rpOf[b.ID] = host
	rp.accepted = append(rp.accepted, "enrolled "+host)
	return nil
}

func (rp *fakeRP) finishAssertion(host, origin string, body []byte) error {
	var b struct{ ID, ClientData, AuthData, Signature string }
	if json.Unmarshal(body, &b) != nil {
		return errors.New("bad body")
	}
	clientData, _ := base64.RawURLEncoding.DecodeString(b.ClientData)
	authData, _ := base64.RawURLEncoding.DecodeString(b.AuthData)
	signature, _ := base64.RawURLEncoding.DecodeString(b.Signature)
	if err := rp.clientData(clientData, "webauthn.get", origin); err != nil {
		return err
	}
	if err := authFlags(authData, host); err != nil {
		return err
	}
	rp.mu.Lock()
	defer rp.mu.Unlock()
	key := rp.keys[b.ID]
	if key == nil || rp.rpOf[b.ID] != host {
		return errors.New("unknown credential")
	}
	clientHash := sha256.Sum256(clientData)
	signed := sha256.Sum256(append(append([]byte(nil), authData...), clientHash[:]...))
	if !ecdsa.VerifyASN1(key, signed[:], signature) {
		return errors.New("signature rejected")
	}
	rp.accepted = append(rp.accepted, "signed in "+host)
	return nil
}

func (rp *fakeRP) acceptedNow() []string {
	rp.mu.Lock()
	defer rp.mu.Unlock()
	return append([]string(nil), rp.accepted...)
}
