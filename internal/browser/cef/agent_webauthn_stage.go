package cef

import (
	"context"
	"time"
)

type webAuthnFault string

func (webAuthnFault) Error() string { return ErrWebAuthn.Error() }
func (webAuthnFault) Unwrap() error { return ErrWebAuthn }

func webAuthnCause(err error) string {
	if fault, ok := err.(webAuthnFault); ok {
		return string(fault)
	}
	return "helper_failed"
}

func webAuthnReplyFault(reply []byte) webAuthnFault {
	doc, ok := webAuthnStrictObject(reply)
	if ok && len(doc) == 2 {
		outcome, _ := webAuthnJSONString(doc["outcome"])
		if _, ok := webAuthnJSONString(doc["message"]); ok {
			switch outcome {
			case "busy", "denied", "cancelled", "expired", "invalid", "failed":
				return webAuthnFault("helper_" + outcome)
			}
		}
	}
	return "helper_reply_malformed"
}

// Only the caller settles; a late worker can publish once without blocking or touching the page.
func (h *webAuthnHook) ask(p *webAuthnPending, deadline time.Time, request WebAuthnRequest) (WebAuthnAnswer, error) {
	ctx, cancel := context.WithDeadline(p.ctx, deadline)
	defer cancel()
	type result struct {
		answer WebAuthnAnswer
		err    error
	}
	done := make(chan result, 1)
	h.mu.Lock()
	if p.ctx.Err() != nil {
		h.mu.Unlock()
		return WebAuthnAnswer{}, webAuthnFault("helper_closed")
	}
	h.asking, p.stage = true, "helper"
	h.mu.Unlock()
	h.observe(WebAuthnOutcome{Type: request.Type, Outcome: "asked", Stage: "helper"})
	h.wg.Add(1)
	go func() {
		defer h.wg.Done()
		answer, err := h.helper.Ceremony(ctx, request)
		h.mu.Lock()
		h.asking = false
		h.mu.Unlock()
		done <- result{answer, err}
	}()
	var r result
	select {
	case r = <-done:
	case <-ctx.Done():
		if p.ctx.Err() != nil {
			select {
			case <-done:
			case <-h.ctx.Done():
			case <-time.After(webAuthnCallTimeout):
			}
		}
	}
	if h.ctx.Err() != nil {
		return WebAuthnAnswer{}, webAuthnFault("helper_closed")
	}
	if r.err == webAuthnFault("helper_late") {
		return WebAuthnAnswer{}, r.err
	}
	if ctx.Err() != nil || !time.Now().Before(deadline) {
		return WebAuthnAnswer{}, webAuthnFault("helper_timeout")
	}
	if r.err == nil {
		h.observe(WebAuthnOutcome{Type: request.Type, Outcome: "answered", Stage: "helper"})
	}
	return r.answer, r.err
}
