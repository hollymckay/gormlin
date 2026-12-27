package cef

// agent_webauthn_ceremony.go covers authentication ceremonies.

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"sync"
	"time"
)

// webAuthnCall is one request as the shim sends it, past its id, which ceremony decodes first.
type webAuthnCall struct {
	Type    string          `json:"type"`
	Options json.RawMessage `json:"options"`
}

// webAuthnOptions is the part of the page's options the hook itself reads.
type webAuthnOptions struct {
	Challenge string `json:"challenge"`
	RP        *struct {
		ID *string `json:"id"`
	} `json:"rp"`
	RPID    *string  `json:"rpId"`
	Timeout *float64 `json:"timeout"`
}

// ceremony checks, dispatches and settles one binding call; entry is the
// calling context's record when the call arrived, nil when none was known.
func (h *webAuthnHook) ceremony(contextID *int, entry *webAuthnContext, payload string, p *webAuthnPending) {
	defer h.wg.Done()
	defer p.cancel(nil)
	// Only exact shim markers may reach the log without a request id or settlement.
	switch payload {
	case "conditional_parked":
		h.observe(WebAuthnOutcome{Type: "webauthn.get", Outcome: "parked", Stage: "entry", Cause: payload})
		return
	case "interfaces_missing", "already_aborted", "options_unreadable", "payload_oversized":
		h.observe(WebAuthnOutcome{Outcome: "refused", Stage: "entry", Cause: payload})
		return
	}
	// The id is decoded on its own first: a request with a readable id is a pending shim promise, so every later refusal settles it.
	var head struct {
		ID *int64 `json:"id"`
	}
	if json.Unmarshal([]byte(payload), &head) != nil || head.ID == nil {
		h.observe(WebAuthnOutcome{Outcome: "refused", Stage: "entry", Cause: "request_malformed"})
		return
	}
	id := *head.ID
	var call webAuthnCall
	var options webAuthnOptions
	callErr := json.Unmarshal([]byte(payload), &call)
	ceremony := map[string]string{"create": "webauthn.create", "get": "webauthn.get"}[call.Type]
	// release frees the page's one ceremony before its settle, so a request the page makes on settling is not refused as busy.
	release := sync.OnceValue(func() bool { return h.finish(p, ceremony) })
	defer release()
	var challengeBytes int
	var settleBy time.Time
	settle := func(stage, cause string) {
		if release() {
			return
		}
		h.refuse(entry, id, settleBy)
		h.observe(WebAuthnOutcome{Type: ceremony, Outcome: "refused", Stage: stage, Cause: cause, ChallengeBytes: challengeBytes})
	}
	if callErr != nil || json.Unmarshal(call.Options, &options) != nil {
		settle("entry", "request_malformed")
		return
	}
	var named *string
	switch ceremony {
	case "webauthn.create":
		if options.RP == nil {
			settle("entry", "request_malformed")
			return
		}
		named = options.RP.ID
	case "webauthn.get":
		named = options.RPID
	default:
		settle("entry", "request_malformed")
		return
	}
	// The allowlist comes first: a named RP outside it never reaches a DevTools read or the helper.
	if named != nil && !webAuthnRPAllowed(*named) {
		settle("entry", "rp_not_allowed")
		return
	}
	h.mu.Lock()
	h.waitForAbort(p)
	busy := h.busy || h.asking || p.ctx.Err() != nil
	if !busy {
		h.busy = true
		webAuthnOwners.Store(h, p)
	}
	h.mu.Unlock()
	if busy {
		settle("entry", h.busyCause())
		return
	}
	if cause := webAuthnCaller(contextID, entry); cause != "" {
		settle("entry", cause)
		return
	}
	caller := *entry
	root, cause := h.root(p.ctx, caller)
	if cause == "" {
		cause = h.checkEntry(p, caller, root)
	}
	if cause != "" {
		settle("entry", cause)
		return
	}
	origin, host, cause := webAuthnOrigin(root.securityOrigin)
	if cause != "" {
		settle("entry", cause)
		return
	}
	rpID := host
	if named != nil {
		rpID = *named
	}
	if !webAuthnRPAllowed(rpID) {
		settle("entry", "rp_not_allowed")
		return
	}
	if !webAuthnRPValid(rpID, host) {
		settle("entry", "rp_mismatch")
		return
	}
	challenge, cause := decodeWebAuthnChallenge(options.Challenge)
	if cause != "" {
		challengeBytes = len(challenge)
		settle("entry", cause)
		return
	}
	clientData := webAuthnClientData(ceremony, challenge, origin)
	// The context the call came from must still be the one recorded at its arrival before the helper is asked.
	if !h.stillCaller(contextID, caller) {
		settle("entry", "context_changed")
		return
	}
	timeout := webAuthnTimeoutMax
	if options.Timeout != nil && *options.Timeout > 0 && *options.Timeout < float64(webAuthnTimeoutMax/time.Millisecond) {
		timeout = max(time.Duration(*options.Timeout)*time.Millisecond, webAuthnTimeoutMin)
	}
	deadline := time.Now().Add(min(timeout, webAuthnHelperExchangeMax))
	settleBy = deadline.Add(webAuthnCallTimeout)
	answer, err := h.ask(p, deadline, WebAuthnRequest{Type: ceremony, RPID: rpID, Origin: origin,
		ClientDataHash: sha256.Sum256(clientData), Options: call.Options})
	if err != nil {
		settle("helper", webAuthnCause(err))
		return
	}
	credential, ok := webAuthnCredential(ceremony, answer, clientData)
	if !ok {
		settle("helper", "answer_malformed")
		return
	}
	// The calling context must still be the root's live default context, and the root must still hold the same document.
	if !h.stillCaller(contextID, caller) {
		settle("resolution", "context_changed")
		return
	}
	resolution, cancel := context.WithDeadline(p.ctx, settleBy)
	defer cancel()
	if cause := h.sameDocument(resolution, caller, root); cause != "" {
		settle("resolution", cause)
		return
	}
	if release() {
		return
	}
	if h.ctx.Err() != nil {
		h.observe(WebAuthnOutcome{Type: ceremony, Outcome: "refused", Stage: "resolution", Cause: "closed"})
		return
	}
	if !h.deliver(settleBy, map[string]any{"uniqueContextId": caller.uniqueID}, map[string]any{"id": id, "ok": true, "credential": credential}) {
		h.observe(WebAuthnOutcome{Type: ceremony, Outcome: "refused", Stage: "resolution", Cause: "delivery_failed"})
		return
	}
	h.observe(WebAuthnOutcome{Type: ceremony, Outcome: "delivered", Stage: "resolution"})
}
