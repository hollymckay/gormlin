//go:build windows || darwin || linux

package cef

// agent_passkeys.go covers virtual authenticator.

// agent_passkeys.go -- gormlin's own WebAuthn authenticator on one headless
// agent page (shim_agent_passkeys.c): Chromium's virtual authenticator,
// driven over the page's in-process DevTools channel, so no debugging
// listener opens and no OS authenticator is reached. Gormlin alone sets user
// verification and reads the private keys; errors carry fixed text only,
// never a DevTools reply, which can name a credential. The same channel
// carries the WebAuthn hook (agent_webauthn.go) on a bridge of its own.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"time"
)

// PasskeyCap is the most credentials a profile keeps. Chromium 158's virtual
// CTAP2 device itself refuses a fourth discoverable credential and bounds no
// other kind, so the caller removes each credential past the cap (Remove).
const PasskeyCap = 20

// passkeyReadMax bounds one credential listing; a page that enrolled more since the last read fails the read, never truncates it.
const passkeyReadMax = 4 * PasskeyCap

// passkeyReplyMax bounds one DevTools reply the bridge parses; the shim drops a larger one before Go sees it.
const passkeyReplyMax = 1 << 20

// Message id bases: every bridge on a page sees every reply, so each kind's ids start apart and no bridge takes another's reply.
const (
	agentPasskeyIDBase  = 1 << 30
	agentWebAuthnIDBase = 1 << 29
)

// Passkey is one credential of the authenticator, its PKCS#8 private key included.
type Passkey struct {
	CredentialID []byte `json:"credentialId"`
	Discoverable bool   `json:"isResidentCredential"`
	RPID         string `json:"rpId"`
	PrivateKey   []byte `json:"privateKey"`
	UserHandle   []byte `json:"userHandle,omitempty"`
	SignCount    uint32 `json:"signCount"`
}

// ErrPasskeys is every authenticator failure's one cause; a DevTools error text is never joined to it.
var ErrPasskeys = errors.New("cef: the page's passkey authenticator failed")

// AgentPasskeys is the authenticator attached to one agent page. Its
// messages and events reach only this value; after Close none does.
type AgentPasskeys struct {
	bridge *agentDevTools

	mu            sync.Mutex
	authenticator string
	changed       chan struct{} // closed and replaced on each credential added or used
}

// OpenPasskeys attaches gormlin's authenticator to the page and loads
// passkeys into it. userVerified is the trusted profile policy's answer;
// nothing the page or a caller sends changes it. A failure leaves no
// authenticator attached.
func (t *AgentCreationTicket) OpenPasskeys(ctx context.Context, userVerified bool, passkeys []Passkey) (*AgentPasskeys, error) {
	if len(passkeys) > PasskeyCap {
		return nil, ErrPasskeys
	}
	s, err := t.agentSession()
	if err != nil {
		return nil, err
	}
	a := &AgentPasskeys{changed: make(chan struct{})}
	a.bridge = newAgentDevTools(s, agentPasskeyIDBase, a.event)
	if err := a.bridge.attach(ctx); err != nil {
		return nil, ErrPasskeys
	}
	if err := a.configure(ctx, userVerified, passkeys); err != nil {
		a.Close(context.WithoutCancel(ctx))
		return nil, ErrPasskeys
	}
	return a, nil
}

func (a *AgentPasskeys) configure(ctx context.Context, userVerified bool, passkeys []Passkey) error {
	if _, err := a.bridge.call(ctx, "WebAuthn.enable", map[string]any{"enableUI": false}); err != nil {
		return err
	}
	raw, err := a.bridge.call(ctx, "WebAuthn.addVirtualAuthenticator", map[string]any{"options": map[string]any{
		"protocol": "ctap2", "ctap2Version": "ctap2_1", "transport": "internal", "hasResidentKey": true,
		"hasUserVerification": true, "isUserVerified": userVerified, "automaticPresenceSimulation": true,
	}})
	if err != nil {
		return err
	}
	var added struct {
		AuthenticatorID string `json:"authenticatorId"`
	}
	if json.Unmarshal(raw, &added) != nil || added.AuthenticatorID == "" {
		return ErrPasskeys
	}
	a.mu.Lock()
	a.authenticator = added.AuthenticatorID
	a.mu.Unlock()
	for _, p := range passkeys {
		if _, err := a.bridge.call(ctx, "WebAuthn.addCredential", map[string]any{"authenticatorId": added.AuthenticatorID, "credential": p}); err != nil {
			return err
		}
	}
	return nil
}

func (a *AgentPasskeys) authenticatorID() string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.authenticator
}

// Passkeys is every credential the authenticator holds now, private keys included.
func (a *AgentPasskeys) Passkeys(ctx context.Context) ([]Passkey, error) {
	raw, err := a.bridge.call(ctx, "WebAuthn.getCredentials", map[string]any{"authenticatorId": a.authenticatorID()})
	if err != nil {
		return nil, err
	}
	var got struct {
		Credentials []Passkey `json:"credentials"`
	}
	if json.Unmarshal(raw, &got) != nil || len(got.Credentials) > passkeyReadMax {
		return nil, ErrPasskeys
	}
	return got.Credentials, nil
}

// Remove deletes one credential from the authenticator.
func (a *AgentPasskeys) Remove(ctx context.Context, credentialID []byte) error {
	_, err := a.bridge.call(ctx, "WebAuthn.removeCredential", map[string]any{"authenticatorId": a.authenticatorID(), "credentialId": credentialID})
	return err
}

// Changed closes at the next credential the page adds or uses.
func (a *AgentPasskeys) Changed() <-chan struct{} {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.changed
}

// Close removes the authenticator and detaches the bridge; a message that
// arrives after it finds no bridge. It is idempotent and runs also after the
// page has retired.
func (a *AgentPasskeys) Close(ctx context.Context) {
	if a.bridge.isClosed() {
		return
	}
	if id := a.authenticatorID(); id != "" {
		_, _ = a.bridge.call(ctx, "WebAuthn.removeVirtualAuthenticator", map[string]any{"authenticatorId": id})
	}
	a.bridge.detach(ctx)
}

// event signals Changed for a WebAuthn credential event of this authenticator.
func (a *AgentPasskeys) event(message []byte) {
	var m struct {
		Method string `json:"method"`
		Params struct {
			AuthenticatorID string `json:"authenticatorId"`
		} `json:"params"`
	}
	if json.Unmarshal(message, &m) != nil {
		return
	}
	switch m.Method {
	case "WebAuthn.credentialAdded", "WebAuthn.credentialAsserted", "WebAuthn.credentialUpdated", "WebAuthn.credentialDeleted":
		a.mu.Lock()
		if m.Params.AuthenticatorID != "" && m.Params.AuthenticatorID == a.authenticator {
			close(a.changed)
			a.changed = make(chan struct{})
		}
		a.mu.Unlock()
	}
}

// Failed page setup fences the bridge immediately; only engine cleanup gets a fresh deadline.
const failedAttachCloseTimeout = 500 * time.Millisecond

// These fixed steps preserve ErrWebAuthn without carrying an engine reply.
var (
	ErrWebAuthnBridge  = fmt.Errorf("bridge_attach: %w", ErrWebAuthn)
	ErrWebAuthnInstall = fmt.Errorf("hook_install: %w", ErrWebAuthn)
)

// AgentWebAuthn is the WebAuthn hook (agent_webauthn.go) attached to one agent page on its own bridge; after Close it settles nothing.
type AgentWebAuthn struct {
	bridge *agentDevTools
	hook   *webAuthnHook
}

// OpenWebAuthn attaches the hook before the page's scripts; helper answers
// its checked requests and observe receives each request's outcome. A
// failure leaves no hook attached.
func (t *AgentCreationTicket) OpenWebAuthn(ctx context.Context, helper WebAuthnHelper, observe func(WebAuthnOutcome)) (*AgentWebAuthn, error) {
	if helper == nil {
		return nil, ErrWebAuthnInstall
	}
	s, err := t.agentSession()
	if err != nil {
		return nil, ErrWebAuthnBridge
	}
	w := &AgentWebAuthn{bridge: newAgentDevTools(s, agentWebAuthnIDBase, nil)}
	w.hook = newWebAuthnHook(w.bridge, helper, observe)
	w.bridge.event = w.hook.event
	if err := w.bridge.attach(ctx); err != nil {
		w.hook.close(ctx)
		return nil, ErrWebAuthnBridge
	}
	return w.install(ctx)
}

func (w *AgentWebAuthn) install(ctx context.Context) (*AgentWebAuthn, error) {
	if err := w.hook.install(ctx); err != nil {
		w.closeWithin(ctx, failedAttachCloseTimeout)
		return nil, ErrWebAuthnInstall
	}
	return w, nil
}

// closeWithin closes the hook under a fresh deadline d, so a caller context that has ended or carries no deadline neither skips nor unbounds the detach and join.
func (w *AgentWebAuthn) closeWithin(ctx context.Context, d time.Duration) {
	cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), d)
	defer cancel()
	w.Close(cleanup)
}

// Close cancels the page's ceremonies and detaches the bridge; it is idempotent and runs also after the page has retired.
func (w *AgentWebAuthn) Close(ctx context.Context) {
	w.hook.stop()
	if !w.bridge.isClosed() {
		w.bridge.detach(ctx)
	}
	w.hook.wait(ctx)
}
