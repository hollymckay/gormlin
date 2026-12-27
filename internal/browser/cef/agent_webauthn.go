package cef

// agent_webauthn.go covers authentication hook events.

// agent_webauthn.go -- gormlin's WebAuthn hook on one agent page: the shim
// (agent_webauthn.js) runs before page scripts and hands each create or get
// to a Runtime binding; the hook checks the browser's own record of the
// calling document (agent_webauthn_origin.go), asks the helper, and settles
// the request only in the calling context while that document still holds
// the root frame. Only diagnostic receipts include a validated page origin.

import (
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"sync"
	"time"
)

//go:embed agent_fields.js
var agentFieldsScript string

//go:embed agent_webauthn.js
var webAuthnShim string

const (
	// webAuthnBinding is the Runtime binding the shim calls; webAuthnSettle is the shim's non-writable settle function.
	webAuthnBinding = "__gormlinWebAuthnRequest"
	webAuthnSettle  = "__gormlinWebAuthnSettle"
	// webAuthnSettlePrefix and ")" wrap one settle record, a JSON object, into the expression evaluated in the calling context.
	webAuthnSettlePrefix = "globalThis." + webAuthnSettle + "("
	// webAuthnPayloadMax bounds one request the page hands the binding in UTF-8 bytes; a larger one is dropped unread, so agent_webauthn.js's payloadMax must equal it, because the shim rejects a larger request itself.
	webAuthnPayloadMax = 64 << 10
	// webAuthnFieldMax bounds each byte field of the helper's answer.
	webAuthnFieldMax = 16 << 10
	// W3C WebAuthn Level 3 §13.4.3 recommends at least 16 bytes but sets no maximum,
	// so the base64url payload budget alone bounds the decoded challenge.
	webAuthnChallengeMax = webAuthnPayloadMax * 3 / 4
	// webAuthnTimeoutMax bounds one ceremony and is the default when the page names none (WebAuthn Level 3 §15.1's recommended upper range).
	webAuthnTimeoutMax = 10 * time.Minute
	// webAuthnTimeoutMin keeps a page's tiny timeout from refusing before the helper can answer.
	webAuthnTimeoutMin = 30 * time.Second
	// webAuthnCallTimeout bounds each DevTools call of a ceremony.
	webAuthnCallTimeout = 5 * time.Second
)

// ErrWebAuthn is every hook failure's one cause; a DevTools error text is never joined to it.
var ErrWebAuthn = errors.New("cef: the page's WebAuthn hook failed")

// WebAuthnRequest is one checked ceremony handed to the helper.
type WebAuthnRequest struct {
	Type           string   // "webauthn.create" or "webauthn.get"
	RPID           string   // the allowlisted RP ID, valid for Origin
	Origin         string   // the root frame's securityOrigin as the browser reports it
	ClientDataHash [32]byte // SHA-256 of the clientDataJSON the page receives
	// Options is the page's options in WebAuthn's JSON form (byte fields in base64url); it is page input, bounded but unchecked.
	Options json.RawMessage
}

// WebAuthnAnswer is the authenticator's answer to one request; create fills
// AttestationObject, get fills Signature, and both fill AuthenticatorData.
type WebAuthnAnswer struct {
	CredentialID            []byte
	AuthenticatorAttachment string
	Transports              []string
	AttestationObject       []byte
	AuthenticatorData       []byte
	PublicKey               []byte
	PublicKeyAlgorithm      int64
	Signature               []byte
	UserHandle              []byte
}

// WebAuthnHelper runs one ceremony with an authenticator; it never sees page-supplied client data.
type WebAuthnHelper interface {
	Ceremony(ctx context.Context, request WebAuthnRequest) (WebAuthnAnswer, error)
}

// WebAuthnOutcome reports shim activity and ceremony results with fixed causes.
type WebAuthnOutcome struct {
	Type, Outcome, Stage, Cause string
	ChallengeBytes              int    // Only challenge_too_long reports the decoded length.
	Origin                      string // Diagnostic only; the root frame supplies the ceremony origin.
}

// webAuthnDevTools is the page's DevTools channel the hook drives.
type webAuthnDevTools interface {
	call(ctx context.Context, method string, params any) (json.RawMessage, error)
}

// webAuthnContext is the browser's record of one execution context.
type webAuthnContext struct {
	uniqueID  string
	frameID   string
	origin    string
	isDefault bool
}

// webAuthnRoot is the browser's record of the root frame's document.
type webAuthnRoot struct {
	frameID, loaderID, securityOrigin string
}

type webAuthnHook struct {
	dt      webAuthnDevTools
	helper  WebAuthnHelper
	observe func(WebAuthnOutcome)
	ctx     context.Context
	cancel  context.CancelFunc
	wg      sync.WaitGroup
	// spawn starts one ceremony; event calls it under mu, so it must not block.
	spawn func(func())

	mu          sync.Mutex
	contexts    map[int]webAuthnContext
	lastReceipt <-chan struct{}
	busy        bool // one ceremony per page at a time, as a browser allows
	asking      bool // a timed-out worker still occupies the helper until it returns
	closed      bool
}

func newWebAuthnHook(dt webAuthnDevTools, helper WebAuthnHelper, observe func(WebAuthnOutcome)) *webAuthnHook {
	ctx, cancel := context.WithCancel(context.Background())
	if observe == nil {
		observe = func(WebAuthnOutcome) {}
	}
	return &webAuthnHook{dt: dt, helper: helper, observe: observe, ctx: ctx, cancel: cancel, contexts: map[int]webAuthnContext{},
		spawn: func(run func()) { go run() }}
}

// install reports execution contexts, adds the binding and runs the shim and the
// field watcher in every document before its own scripts, the current one included.
func (h *webAuthnHook) install(ctx context.Context) error {
	if _, err := h.dt.call(ctx, "Runtime.enable", map[string]any{}); err != nil {
		return ErrWebAuthn
	}
	if _, err := h.dt.call(ctx, "Runtime.addBinding", map[string]any{"name": webAuthnBinding}); err != nil {
		return ErrWebAuthn
	}
	// Blink needs the Page agent enabled for later documents; runImmediately covers only existing frames.
	if _, err := h.dt.call(ctx, "Page.enable", map[string]any{}); err != nil {
		return ErrWebAuthn
	}
	if _, err := h.dt.call(ctx, "Page.addScriptToEvaluateOnNewDocument", map[string]any{"source": webAuthnShim, "runImmediately": true}); err != nil {
		return ErrWebAuthn
	}
	// A script of its own: the shim returns early on a page without WebAuthn, which every http page is.
	if _, err := h.dt.call(ctx, "Page.addScriptToEvaluateOnNewDocument", map[string]any{"source": agentFieldsScript, "runImmediately": true}); err != nil {
		return ErrWebAuthn
	}
	return nil
}

// close cancels every ceremony and waits for them under ctx; no answer is settled after it.
func (h *webAuthnHook) close(ctx context.Context) {
	h.stop()
	h.wait(ctx)
}

// stop ignores every later event and cancels every ceremony's helper and reads.
func (h *webAuthnHook) stop() {
	h.mu.Lock()
	h.closed = true
	h.mu.Unlock()
	h.cancel()
}

// wait joins the ceremonies under ctx.
func (h *webAuthnHook) wait(ctx context.Context) {
	done := make(chan struct{})
	go func() {
		h.wg.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-ctx.Done():
	}
}

// event records the page's execution contexts and starts a ceremony per binding call; it never blocks.
func (h *webAuthnHook) event(message []byte) {
	var m struct {
		Method string `json:"method"`
		Params struct {
			Frame   *webAuthnNavigation `json:"frame"`
			Context *struct {
				ID       *int   `json:"id"`
				UniqueID string `json:"uniqueId"`
				Origin   string `json:"origin"`
				AuxData  struct {
					FrameID   string `json:"frameId"`
					IsDefault bool   `json:"isDefault"`
				} `json:"auxData"`
			} `json:"context"`
			ExecutionContextID *int   `json:"executionContextId"`
			Name               string `json:"name"`
			Payload            string `json:"payload"`
		} `json:"params"`
	}
	if json.Unmarshal(message, &m) != nil {
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.closed {
		return
	}
	switch m.Method {
	case "Runtime.executionContextCreated":
		if c := m.Params.Context; c != nil && c.ID != nil {
			h.contexts[*c.ID] = webAuthnContext{uniqueID: c.UniqueID, frameID: c.AuxData.FrameID, origin: c.Origin, isDefault: c.AuxData.IsDefault}
		}
	case "Runtime.executionContextDestroyed":
		if m.Params.ExecutionContextID != nil {
			h.lost(m.Params.ExecutionContextID, nil)
			delete(h.contexts, *m.Params.ExecutionContextID)
		}
	case "Runtime.executionContextsCleared":
		h.lost(nil, nil)
		clear(h.contexts)
	case "Page.frameNavigated":
		if m.Params.Frame != nil {
			h.lost(nil, m.Params.Frame)
		}
	case "Runtime.bindingCalled":
		if m.Params.Name != webAuthnBinding {
			return
		}
		// The caller's record is read here, under mu and in event order, so no later context event can stand in for it.
		var caller *webAuthnContext
		if id := m.Params.ExecutionContextID; id != nil {
			if c, ok := h.contexts[*id]; ok {
				caller = &c
			}
		}
		contextID, payload := m.Params.ExecutionContextID, m.Params.Payload
		if h.abort(caller, payload) {
			return
		}
		h.wg.Add(1)
		// Chain only diagnostic markers so requests cannot overtake entry or serialize concurrent ceremonies.
		previous := h.lastReceipt
		receipt, marker := WebAuthnOutcome{Outcome: "refused", Stage: "entry", Cause: "payload_dropped"}, true
		if len(payload) <= webAuthnPayloadMax {
			receipt, marker = webAuthnReceipt(payload, caller)
		} else {
			payload = ""
		}
		var done chan struct{}
		var pending *webAuthnPending
		if marker {
			done = make(chan struct{})
			h.lastReceipt = done
		} else {
			pending = h.register(caller, payload)
		}
		h.spawn(func() {
			if previous != nil {
				<-previous
			}
			if marker {
				defer h.wg.Done()
				defer close(done)
				h.observe(receipt)
				return
			}
			h.ceremony(contextID, caller, payload, pending)
		})
	}
}
