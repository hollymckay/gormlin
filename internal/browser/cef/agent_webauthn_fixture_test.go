package cef

// agent_webauthn_fixture_test.go covers hook and helper fixtures.

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"
)

// webAuthnWait bounds every wait of these tests on the hook, the helper or the page.
const webAuthnWait = 5 * time.Second

const webAuthnGoogleOrigin = "https://accounts.google.com"

// webAuthnFakeDevTools is the page's DevTools as the hook sees it: a root
// frame record the test edits, and every settle the hook evaluates.
type webAuthnFakeDevTools struct {
	mu      sync.Mutex
	frame   map[string]any
	settles []webAuthnSettled
	eval    func(expression string) // the page test's real page, when set
	missing bool                    // the page dropped the promise before evaluation
	scripts []string                // the sources installed for every new document
}

type webAuthnSettled struct {
	target map[string]any // the evaluate's context selector
	record map[string]any // the settle record the shim receives
}

func (d *webAuthnFakeDevTools) call(_ context.Context, method string, params any) (json.RawMessage, error) {
	switch method {
	case "Page.addScriptToEvaluateOnNewDocument":
		d.mu.Lock()
		defer d.mu.Unlock()
		d.scripts = append(d.scripts, params.(map[string]any)["source"].(string))
	case "Page.getFrameTree":
		d.mu.Lock()
		defer d.mu.Unlock()
		return json.Marshal(map[string]any{"frameTree": map[string]any{"frame": d.frame}})
	case "Runtime.evaluate":
		p := params.(map[string]any)
		expression := p["expression"].(string)
		body, _ := strings.CutPrefix(expression, webAuthnSettlePrefix)
		body, _ = strings.CutSuffix(body, ")")
		var record map[string]any
		if err := json.Unmarshal([]byte(body), &record); err != nil {
			return nil, err
		}
		target := map[string]any{}
		for _, k := range []string{"contextId", "uniqueContextId"} {
			if v, ok := p[k]; ok {
				target[k] = v
			}
		}
		d.mu.Lock()
		d.settles = append(d.settles, webAuthnSettled{target: target, record: record})
		eval := d.eval
		d.mu.Unlock()
		if eval != nil {
			eval(expression)
		}
		return json.Marshal(map[string]any{"result": map[string]any{"type": "boolean", "value": !d.missing}})
	}
	return json.RawMessage(`{}`), nil
}

func (d *webAuthnFakeDevTools) setFrame(key string, value any) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if value == nil {
		delete(d.frame, key)
		return
	}
	d.frame[key] = value
}

// answered is every settle that carried an answer; a refusal is no answer.
func (d *webAuthnFakeDevTools) answered() []webAuthnSettled {
	d.mu.Lock()
	defer d.mu.Unlock()
	var out []webAuthnSettled
	for _, s := range d.settles {
		if s.record["ok"] == true {
			out = append(out, s)
		}
	}
	return out
}

// webAuthnFakeHelper answers every request; with hold set it first reports
// held and waits for release, and with deaf set it ignores cancellation as a
// stuck authenticator link would.
type webAuthnFakeHelper struct {
	mu       sync.Mutex
	requests []WebAuthnRequest
	contexts []context.Context
	held     chan struct{}
	release  chan struct{}
	deaf     bool
	fault    error
}

func (f *webAuthnFakeHelper) Ceremony(ctx context.Context, request WebAuthnRequest) (WebAuthnAnswer, error) {
	f.mu.Lock()
	f.requests = append(f.requests, request)
	f.contexts = append(f.contexts, ctx)
	held, release, done := f.held, f.release, ctx.Done()
	if f.deaf {
		done = nil
	}
	f.mu.Unlock()
	if held != nil {
		held <- struct{}{}
		select {
		case <-release:
		case <-done:
			return WebAuthnAnswer{}, ctx.Err()
		}
	}
	if f.fault != nil {
		return WebAuthnAnswer{}, f.fault
	}
	a := WebAuthnAnswer{CredentialID: []byte("fixture-credential"), AuthenticatorAttachment: "cross-platform",
		AuthenticatorData: make([]byte, 37)}
	if request.Type == "webauthn.create" {
		a.AttestationObject, a.Transports, a.PublicKeyAlgorithm = []byte{0xa3, 0x63, 0x66, 0x6d, 0x74}, []string{"hybrid"}, -7
	} else {
		a.Signature, a.UserHandle = []byte{0x30, 0x44}, []byte("fixture-user")
	}
	return a, nil
}

func (f *webAuthnFakeHelper) calls() []WebAuthnRequest {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]WebAuthnRequest(nil), f.requests...)
}

// webAuthnFixture is one hook on a page whose root frame "root" holds origin, with default context 7 ("unique-7") in it.
type webAuthnFixture struct {
	t        *testing.T
	origin   string
	dt       *webAuthnFakeDevTools
	helper   *webAuthnFakeHelper
	hook     *webAuthnHook
	outcomes chan WebAuthnOutcome
}

func newWebAuthnFixture(t *testing.T, origin string) *webAuthnFixture {
	t.Helper()
	f := &webAuthnFixture{t: t, origin: origin, helper: &webAuthnFakeHelper{}, outcomes: make(chan WebAuthnOutcome, 16),
		dt: &webAuthnFakeDevTools{frame: map[string]any{"id": "root", "loaderId": "loader-1", "securityOrigin": origin, "url": origin + "/"}}}
	f.hook = newWebAuthnHook(f.dt, f.helper, func(o WebAuthnOutcome) { f.outcomes <- o })
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), webAuthnWait)
		defer cancel()
		f.hook.close(ctx)
	})
	f.context(7, "unique-7", "root", true)
	return f
}

func (f *webAuthnFixture) event(method string, params map[string]any) {
	message, err := json.Marshal(map[string]any{"method": method, "params": params})
	if err != nil {
		f.t.Fatal(err)
	}
	f.hook.event(message)
}

// context reports an execution context; an empty unique or frame id, or a nil isDefault, is left out of the record.
func (f *webAuthnFixture) context(id int, unique, frame string, isDefault any) {
	aux := map[string]any{"type": "default"}
	if frame != "" {
		aux["frameId"] = frame
	}
	if isDefault != nil {
		aux["isDefault"] = isDefault
	}
	origin := f.origin
	if origin == "" {
		f.dt.mu.Lock()
		origin, _ = f.dt.frame["securityOrigin"].(string)
		f.dt.mu.Unlock()
	}
	c := map[string]any{"id": id, "origin": origin, "name": "", "auxData": aux}
	if unique != "" {
		c["uniqueId"] = unique
	}
	f.event("Runtime.executionContextCreated", map[string]any{"context": c})
}

// request calls the binding from contextID (nil: the browser named none) with one shim payload.
func (f *webAuthnFixture) request(contextID any, payload map[string]any) {
	raw, err := json.Marshal(payload)
	if err != nil {
		f.t.Fatal(err)
	}
	params := map[string]any{"name": webAuthnBinding, "payload": string(raw)}
	if contextID != nil {
		params["executionContextId"] = contextID
	}
	f.event("Runtime.bindingCalled", params)
}

func (f *webAuthnFixture) abort(contextID, id int) {
	f.event("Runtime.bindingCalled", map[string]any{"name": webAuthnBinding, "executionContextId": contextID, "payload": fmt.Sprintf("abort:%d", id)})
}

func (f *webAuthnFixture) outcome() WebAuthnOutcome {
	f.t.Helper()
	for {
		o := f.receipt()
		if o.Outcome != "asked" && o.Outcome != "answered" {
			return o
		}
	}
}

func (f *webAuthnFixture) receipt() WebAuthnOutcome {
	f.t.Helper()
	select {
	case o := <-f.outcomes:
		b64 := base64.RawURLEncoding.EncodeToString
		for _, fragment := range []string{b64(webAuthnChallenge), b64([]byte("fixture-credential")), "MEQ", "private reply", "The phone declined", "Another sign-in"} {
			if strings.Contains(fmt.Sprint(o), fragment) {
				f.t.Fatal("private data in receipt")
			}
		}
		return o
	case <-time.After(webAuthnWait):
		f.t.Fatal("no WebAuthn outcome within the wait")
		return WebAuthnOutcome{}
	}
}
