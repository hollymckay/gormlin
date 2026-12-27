package main

// browser_mcp_passkey_opener.go covers passkey helper startup.

import (
	"context"
	"errors"

	cef "github.com/jeffpierce/gormlin/internal/browser/cef"
)

// headlessWebAuthnHelper is the helper a lease's page hands its checked WebAuthn requests to: the host caBLE helper's client, never nil, so every agent page gets the hook.
func headlessWebAuthnHelper() cef.WebAuthnHelper { return cef.NewWebAuthnHelper() }

// headlessWebAuthnHook is one page's attached WebAuthn hook; *cef.AgentWebAuthn implements it.
type headlessWebAuthnHook interface{ Close(ctx context.Context) }

// headlessWebAuthnOpen attaches the hook to one created page; helper answers its checked requests and observe receives each outcome.
type headlessWebAuthnOpen func(ctx context.Context, helper cef.WebAuthnHelper, observe func(cef.WebAuthnOutcome)) (headlessWebAuthnHook, error)

// headlessWebAuthnOpener is the production lookup: the creation's own agent ticket and nothing else.
func headlessWebAuthnOpener(creation headlessCreation) (headlessWebAuthnOpen, bool) {
	ticket, ok := creation.(*cef.AgentCreationTicket)
	if !ok {
		return nil, false
	}
	return func(ctx context.Context, helper cef.WebAuthnHelper, observe func(cef.WebAuthnOutcome)) (headlessWebAuthnHook, error) {
		w, err := ticket.OpenWebAuthn(ctx, helper, observe)
		if err != nil {
			return nil, err
		}
		return w, nil
	}, true
}

// Retirement joins an admitted open and the first closer without holding p.mu across native calls.
type headlessWebAuthnSlot struct {
	opened chan struct{}
	closed chan struct{}
	hook   headlessWebAuthnHook
}

// The bridge hides engine errors, so consult the shared deadline without logging the error.
func (p *headlessBrowsers) attachFailure(ctx context.Context, role, step string, err error) {
	cause := "other"
	switch {
	case errors.Is(err, context.DeadlineExceeded), ctx.Err() == context.DeadlineExceeded:
		cause = "deadline"
	case errors.Is(err, context.Canceled), ctx.Err() == context.Canceled:
		cause = "cancelled"
	}
	p.log.Warn("headless browser attach failed", "module", "browser", "receipt", true,
		"role", role, "step", step, "cause", cause)
}

// attachWebAuthn reserves the hook before opening it so abandonment cannot race a late attachment.
func (p *headlessBrowsers) attachWebAuthn(ctx context.Context, role string, creation headlessCreation, slot *headlessWebAuthnSlot, closing *bool) error {
	helper := p.webAuthnHelper()
	open, ok := p.webauthn(creation)
	if helper == nil || !ok || open == nil {
		p.attachFailure(ctx, role, "bridge_attach", nil)
		return errors.New("the page's WebAuthn hook was not attached")
	}
	p.mu.Lock()
	if *closing {
		p.mu.Unlock()
		return errors.New("the page closed while its WebAuthn hook was attached")
	}
	slot.opened = make(chan struct{})
	p.mu.Unlock()
	hook, err := open(ctx, helper, func(o cef.WebAuthnOutcome) {
		if o.Origin != "" {
			p.log.Warn("headless browser webauthn", "module", "browser", "receipt", true,
				"ceremony", o.Type, "outcome", o.Outcome, "origin", o.Origin)
			return
		}
		fields := []any{"module", "browser", "receipt", true, "ceremony", o.Type,
			"outcome", o.Outcome, "stage", o.Stage, "cause", o.Cause}
		if o.ChallengeBytes != 0 {
			fields = append(fields, "challenge_bytes", o.ChallengeBytes)
		}
		p.log.Warn("headless browser webauthn", fields...)
	})
	slot.hook = hook
	close(slot.opened)
	if err != nil || hook == nil {
		step := "hook_install"
		if errors.Is(err, cef.ErrWebAuthnBridge) {
			step = "bridge_attach"
		}
		p.attachFailure(ctx, role, step, err)
		return errors.New("the page's WebAuthn hook was not attached")
	}
	p.mu.Lock()
	closed := *closing
	p.mu.Unlock()
	if closed {
		return errors.New("the page closed while its WebAuthn hook was attached")
	}
	p.log.Warn("headless browser webauthn", "module", "browser", "receipt", true, "role", role, "outcome", "attached")
	return nil
}

// Both publication failure and owner release must join Close before either calls Abandon.
func (p *headlessBrowsers) closeWebAuthn(slot *headlessWebAuthnSlot) {
	p.mu.Lock()
	if slot.opened == nil {
		p.mu.Unlock()
		return
	}
	if done := slot.closed; done != nil {
		p.mu.Unlock()
		<-done
		return
	}
	slot.closed = make(chan struct{})
	p.mu.Unlock()
	defer close(slot.closed)
	<-slot.opened
	if slot.hook != nil {
		ctx, cancel := context.WithTimeout(context.Background(), browserMCPPasskeyCloseTimeout)
		defer cancel()
		slot.hook.Close(ctx)
		slot.hook = nil
	}
}

// run saves the authenticator's credentials after each one the page adds or uses, until retire stops it.
func (k *headlessPasskeyKeeper) run() {
	defer close(k.done)
	for {
		changed := k.auth.Changed()
		select {
		case <-changed:
			ctx, cancel := context.WithTimeout(context.Background(), browserMCPPasskeyTimeout)
			k.save(ctx)
			cancel()
		case <-k.stop:
			return
		}
	}
}
