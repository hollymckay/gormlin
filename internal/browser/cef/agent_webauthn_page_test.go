package cef

// agent_webauthn_page_test.go covers page hook installation.

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"
)

// A page's own PublicKeyCredential checks accept what the shipped
// shim resolves with the hook's answer, and a failed installation returns to
// its caller within a bound even when the caller's context has none.
func TestWebAuthnHookPage(t *testing.T) {
	t.Run("failed install detach", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			// The host admits detach but has no pump to answer it.
			host := &Host{log: slog.New(slog.NewTextHandler(io.Discard, nil)), cmdCh: make(chan *doRequest, 1),
				stopCh: make(chan struct{}), doneCh: make(chan struct{})}
			host.initLifecycle()
			bridge := newAgentDevTools(&AgentSession{&FetchSession{host: host}}, agentWebAuthnIDBase, nil)
			w := &AgentWebAuthn{bridge: bridge, hook: newWebAuthnHook(bridge, &webAuthnFakeHelper{}, nil)}
			ctx, cancel := context.WithCancel(t.Context())
			cancel()
			start := time.Now()
			got, err := w.install(ctx)
			if got != nil || !errors.Is(err, ErrWebAuthn) || !strings.Contains(err.Error(), "hook_install") {
				t.Error("failed install did not identify the hook step")
			}
			if elapsed := time.Since(start); elapsed != 500*time.Millisecond || !bridge.isClosed() {
				t.Errorf("unanswered detach took %s, want a fenced bridge after 500ms", elapsed)
			}
		})
	})
	t.Run("failed installation cleanup is bounded", func(t *testing.T) {
		f := newWebAuthnFixture(t, webAuthnGoogleOrigin)
		f.helper.held, f.helper.release, f.helper.deaf = make(chan struct{}, 1), make(chan struct{}), true
		defer close(f.helper.release)
		f.request(7, webAuthnPayload(1, "get", "google.com", webAuthnChallenge))
		select {
		case <-f.helper.held:
		case <-time.After(webAuthnWait):
			t.Fatal("the helper was not asked within the wait")
		}
		// A dropped bridge needs no page, so the join of the stuck ceremony is the only wait.
		bridge := newAgentDevTools(nil, agentWebAuthnIDBase, nil)
		bridge.drop()
		w := &AgentWebAuthn{bridge: bridge, hook: f.hook}
		returned := make(chan struct{})
		go func() {
			w.closeWithin(context.Background(), time.Millisecond)
			close(returned)
		}()
		select {
		case <-returned:
		case <-time.After(webAuthnWait):
			t.Fatal("the failed installation's cleanup did not return within the wait")
		}
	})
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skipf("page step not run: node not found: %v", err)
	}
	t.Logf("page step runs %s", node)
	html, err := os.ReadFile("testdata/webauthn.html")
	if err != nil {
		t.Fatal(err)
	}
	_, script, _ := strings.Cut(string(html), "<script>")
	script, _, _ = strings.Cut(script, "</script>")
	cmd := exec.Command(node, "-e", webAuthnNodeDriver, webAuthnGoogleOrigin)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	var stderr strings.Builder
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	exited := make(chan error, 1)
	reaped := false
	reap := func() error {
		if reaped {
			return nil
		}
		reaped = true
		_ = stdin.Close()
		go func() { exited <- cmd.Wait() }()
		select {
		case err := <-exited:
			return err
		case <-time.After(webAuthnWait):
			_ = cmd.Process.Kill()
			return <-exited
		}
	}
	defer func() { _ = reap() }()
	var writeMu sync.Mutex
	eval := func(source string) {
		line, _ := json.Marshal(map[string]string{"eval": source})
		writeMu.Lock()
		defer writeMu.Unlock()
		_, _ = stdin.Write(append(line, '\n'))
	}
	lines := make(chan string, 16)
	go func() {
		defer close(lines)
		scanner := bufio.NewScanner(stdout)
		scanner.Buffer(make([]byte, 0, 64<<10), 1<<20) // one page message is at most 1 MiB
		for scanner.Scan() {
			lines <- scanner.Text()
		}
		_, _ = io.Copy(io.Discard, stdout)
	}()

	f := newWebAuthnFixture(t, webAuthnGoogleOrigin)
	f.dt.eval = eval
	// readDone reads the page's lines until its report, handing each binding call to the hook as context 7's and returning it.
	readDone := func() (json.RawMessage, []string) {
		var bindings []string
		for {
			var line string
			var open bool
			select {
			case line, open = <-lines:
			case <-time.After(webAuthnWait):
				t.Fatalf("the page sent nothing within the wait; stderr %q", stderr.String())
			}
			if !open {
				t.Fatalf("the page ended early; stderr %q", stderr.String())
			}
			var m struct {
				Binding *string         `json:"binding"`
				Done    json.RawMessage `json:"done"`
				Error   string          `json:"error"`
			}
			if err := json.Unmarshal([]byte(line), &m); err != nil || m.Error != "" {
				t.Fatalf("page line %q: %v", line, err)
			}
			if m.Binding == nil {
				return m.Done, bindings
			}
			bindings = append(bindings, *m.Binding)
			f.event("Runtime.bindingCalled", map[string]any{"name": webAuthnBinding, "payload": *m.Binding, "executionContextId": 7})
		}
	}
	eval(`const binding = __gormlinWebAuthnRequest; delete globalThis.__gormlinWebAuthnRequest;`)
	eval(webAuthnShim)
	eval(`probe().then(fixtureDone)`)
	if done, calls := readDone(); string(done) != `[false,false,{}]` || len(calls) != 0 {
		t.Errorf("missing binding: probes %s, calls %d, want no support", done, len(calls))
	}
	eval(`location.href = 'about:blank'; location.origin = 'null';
	globalThis.__gormlinWebAuthnRequest = binding; const assertion = AuthenticatorAssertionResponse; delete globalThis.AuthenticatorAssertionResponse;`)
	eval(webAuthnShim)
	eval(`fixtureDone(true)`)
	if _, calls := readDone(); len(calls) != 1 || calls[0] != "interfaces_missing" || f.outcome().Cause != "interfaces_missing" {
		t.Errorf("missing interface: %d binding calls, want one refusal receipt", len(calls))
	}
	eval(`globalThis.AuthenticatorAssertionResponse = assertion; location.origin = 'https://accounts.google.com'; location.href = location.origin + '/private?query';`)
	eval(webAuthnShim)
	eval(webAuthnShim)
	eval(`const controller = new AbortController();
	const options = {publicKey: {rpId:'google.com', challenge:new Uint8Array(16)}};
	let parked;
	probe().then(result => {
	  parked = navigator.credentials.get({...options, mediation:'conditional', signal:controller.signal}).catch(e => e.name);
	  fixtureDone(result);
	})`)
	if done, calls := readDone(); string(done) != `[false,false,{}]` || len(calls) != 3 || calls[2] != "conditional_parked" ||
		f.outcome() != (WebAuthnOutcome{Outcome: "installed", Origin: webAuthnGoogleOrigin}) ||
		f.outcome() != (WebAuthnOutcome{Outcome: "entered", Origin: webAuthnGoogleOrigin, Type: "webauthn.get"}) ||
		f.outcome().Cause != "conditional_parked" || len(f.helper.calls()) != 0 {
		t.Fatalf("before abort: probes %s, %d binding calls, want installed then entered then parked and no helper", done, len(calls))
	}
	eval(`controller.abort(); Promise.all([parked, navigator.credentials.get(options).then(c => c.type)]).then(fixtureDone)`)
	if done, calls := readDone(); string(done) != `["AbortError","public-key"]` || len(calls) != 2 || f.outcome().Outcome != "entered" || f.outcome().Outcome != "delivered" {
		t.Fatalf("Continue: %s, %d binding calls, want abort then one delivered get", done, len(calls))
	}
	eval(script)
	var report []struct {
		Type     string   `json:"type"`
		Failures []string `json:"failures"`
	}
	done, _ := readDone()
	if err := json.Unmarshal(done, &report); err != nil {
		t.Fatalf("page report %s: %v", done, err)
	}
	if len(report) != 2 || report[0].Type != "create" || report[1].Type != "get" {
		t.Fatalf("page report %+v, want create then get", report)
	}
	for _, r := range report {
		if len(r.Failures) != 0 {
			t.Errorf("the page's %s checks failed: %v", r.Type, r.Failures)
		}
	}
	// Only the fixed refusal, never the oversized payload, may cross the binding.
	eval(fmt.Sprintf(webAuthnOversizedPage, webAuthnPayloadMax))
	done, bindings := readDone()
	var over struct{ Over string }
	if err := json.Unmarshal(done, &over); err != nil || over.Over != "NotAllowedError" {
		t.Fatalf("the oversized request ended %s (%v), want NotAllowedError", done, err)
	}
	if len(bindings) != 4 || len(bindings[1]) != webAuthnPayloadMax || bindings[3] != "payload_oversized" {
		t.Fatalf("%d binding calls, want one of exactly %d bytes and one size refusal", len(bindings), webAuthnPayloadMax)
	}
	delivered, oversized := 0, 0
	var entered []string
	for range 8 {
		o := f.outcome()
		if o.Outcome == "entered" && o.Origin == webAuthnGoogleOrigin {
			entered = append(entered, o.Type)
		} else if o.Outcome == "delivered" {
			delivered++
		} else if o.Cause == "payload_oversized" {
			oversized++
		}
	}
	if strings.Join(entered, ",") != "webauthn.create,webauthn.get,webauthn.get,webauthn.get" {
		t.Errorf("unexpected publicKey entries: %v", entered)
	}
	if delivered != 3 || oversized != 1 {
		t.Fatalf("delivered %d, size refusals %d, want 3 and 1", delivered, oversized)
	}
	// Class 4: an in-flight abort releases the helper before the next get.
	f.helper.mu.Lock()
	f.helper.held = make(chan struct{}, 1)
	f.helper.mu.Unlock()
	eval(`const active = new AbortController();
	let retry;
	active.signal.addEventListener('abort', () => { retry = navigator.credentials.get(options).then(c => c.type, e => e.name); });
	const pendingGet = navigator.credentials.get({...options, signal:active.signal}).catch(e => e.name);
	fixtureDone(true)`)
	_, sent := readDone()
	select {
	case <-f.helper.held:
	case <-time.After(webAuthnWait):
		t.Fatal("active get never reached helper")
	}
	f.helper.mu.Lock()
	f.helper.held = nil
	f.helper.mu.Unlock()
	var head struct{ ID int }
	if len(sent) != 2 || json.Unmarshal([]byte(sent[1]), &head) != nil {
		t.Fatal("missing active get")
	}
	eval(`active.abort(); Promise.all([pendingGet, retry]).then(fixtureDone)`)
	if done, calls := readDone(); string(done) != `["AbortError","public-key"]` || len(calls) != 3 || calls[1] != fmt.Sprintf("abort:%d", head.ID) {
		t.Errorf("abort and retry: %s, %d binding calls, want marker before retry payload", done, len(calls))
	}
	// Class 4: an abort while reading options rejects without another prompt.
	eval(`const reading = new AbortController();
	navigator.credentials.get({signal:reading.signal, publicKey:{...options.publicKey,
	  get challenge() { reading.abort(); return new Uint8Array(16); }}}).then(c => c.type, e => e.name).then(fixtureDone)`)
	if done, calls := readDone(); string(done) != `"AbortError"` || len(calls) != 2 || calls[1] != "already_aborted" {
		t.Errorf("abort in getter: %s, want AbortError without a prompt", done)
	}
	agentFieldsPage(t, f, eval, readDone)
	if err := reap(); err != nil {
		t.Fatalf("node: %v; stderr %q", err, stderr.String())
	}
	if calls := f.helper.calls(); len(calls) != 6 {
		t.Fatalf("helper calls %d, want 6", len(calls))
	}
}
