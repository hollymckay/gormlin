package main

// browser_mcp_passkey.go covers passkey attachment.

// browser_mcp_passkey.go -- gormlin's own WebAuthn authenticator on a lease's
// first page (internal/browser/cef/agent_passkeys.go). A page bound to a
// profile gets that profile's sealed passkeys before its first call is
// admitted, and every credential it adds or uses is saved back under the
// profile's claim before the page or the claim is dropped. Only the trusted
// composition's profile policy sets user verification; an unbound page gets
// an empty, unverified, memory-only authenticator, so no OS authenticator is
// reached. Nothing here returns or logs a credential, a key or a DevTools reply.

import (
	"context"
	"errors"
	"sync"
	"time"

	cef "github.com/jeffpierce/gormlin/internal/browser/cef"
)

// One page shares one startup budget across the hook and the authenticator.
const browserMCPAttachTimeout = 10 * time.Second

// browserMCPPasskeyTimeout bounds each save, including the final save beside cookie export.
const browserMCPPasskeyTimeout = 2 * time.Second

// browserMCPPasskeyCloseTimeout bounds the detach after the final save; with browserMCPPasskeyTimeout it stays under browserMCPSettleTimeout.
const browserMCPPasskeyCloseTimeout = 500 * time.Millisecond

// headlessPasskeys is one page's attached authenticator; *cef.AgentPasskeys implements it.
type headlessPasskeys interface {
	Passkeys(ctx context.Context) ([]cef.Passkey, error)
	Remove(ctx context.Context, credentialID []byte) error
	Changed() <-chan struct{}
	Close(ctx context.Context)
}

// headlessPasskeyAttach attaches the authenticator to one created page with userVerified fixed by the profile policy.
type headlessPasskeyAttach func(ctx context.Context, userVerified bool, passkeys []cef.Passkey) (headlessPasskeys, error)

// headlessPasskeysOn is the switch for the agent page's authenticator; it stays false until the native CEF page ceremony is proven.
const headlessPasskeysOn = false

// errHeadlessPasskeysOff is the switched-off bridge's refusal; it names the missing proof.
var errHeadlessPasskeysOff = errors.New("passkeys are off: the native CEF page ceremony is not yet proven, so no page gets gormlin's authenticator")

// headlessPasskeysRefused is the attach the production lookup returns while the switch is off.
func headlessPasskeysRefused(context.Context, bool, []cef.Passkey) (headlessPasskeys, error) {
	return nil, errHeadlessPasskeysOff
}

// headlessPasskeyBridge is the production lookup: while the switch is off a
// refusal for every page, else the creation's own agent ticket and nothing else.
func headlessPasskeyBridge(creation headlessCreation) (headlessPasskeyAttach, bool) {
	if !headlessPasskeysOn {
		return headlessPasskeysRefused, true
	}
	ticket, ok := creation.(*cef.AgentCreationTicket)
	if !ok {
		return nil, false
	}
	return func(ctx context.Context, userVerified bool, passkeys []cef.Passkey) (headlessPasskeys, error) {
		a, err := ticket.OpenPasskeys(ctx, userVerified, passkeys)
		if err != nil {
			return nil, err
		}
		return a, nil
	}, true
}

// headlessPasskeyKeeper is one lease's authenticator and the goroutine that saves it on each change.
type headlessPasskeyKeeper struct {
	auth  headlessPasskeys
	claim *browserMCPProfileClaim // nil keeps the authenticator in memory only
	stop  chan struct{}
	done  chan struct{}
	once  sync.Once
	// known is the credential ids kept so far, the restored ones first; only the keeper's goroutine, then retire after it, reads or writes it.
	known map[string]bool
}

// Closing either lifetime interrupts startup before retirement joins the hook opener.
func pageAttachContext(owner, closed <-chan struct{}) (context.Context, context.CancelFunc) {
	ctx, cancel := context.WithTimeout(context.Background(), browserMCPAttachTimeout)
	go func() {
		select {
		case <-owner:
		case <-closed:
		case <-ctx.Done():
		}
		cancel()
	}()
	return ctx, cancel
}

// attachPasskeys gives a lease's published page its authenticator before ready.
// A bound page that cannot get its saved passkeys fails, so no later save
// replaces the record. A creation that is no agent ticket has no bridge and
// gets none; it is never restored, so it never replaces the record either.
func (p *headlessBrowsers) attachPasskeys(lease *headlessLease) error {
	ctx, cancel := pageAttachContext(lease.done, lease.creation.Retired())
	defer cancel()
	if err := p.attachWebAuthn(ctx, "lease", lease.creation, &lease.webauthn, &lease.closing); err != nil {
		return err
	}
	attach, ok := p.passkeys(lease.creation)
	if !ok {
		return nil
	}
	var saved []cef.Passkey
	verified := false
	if lease.profile != nil {
		var err error
		if saved, err = lease.profile.loadPasskeys(); err != nil {
			return err
		}
		verified = lease.profile.userVerification
	}
	auth, err := attach(ctx, verified, saved)
	if errors.Is(err, errHeadlessPasskeysOff) {
		// The page runs without an authenticator; passkeysRestored stays false, so nothing replaces the sealed record.
		p.log.Info("headless browser passkeys off", "module", "browser", "receipt", true, "bound", lease.profile != nil,
			"outcome", "refused", "cause", err.Error())
		return nil
	}
	if lease.profile != nil {
		lease.profile.passkeysAttached(err == nil, len(saved))
	}
	if err != nil {
		p.attachFailure(ctx, "lease", "authenticator", err)
		return errors.New("the page's passkey authenticator was not attached")
	}
	k := &headlessPasskeyKeeper{auth: auth, claim: lease.profile, stop: make(chan struct{}), done: make(chan struct{}),
		known: browserMCPPasskeyIDs(saved)}
	// Under p.mu: either release, which marks closing first, finds the keeper, or the keeper is detached here.
	p.mu.Lock()
	closing := lease.closing
	if !closing {
		lease.passkeys = k
	}
	p.mu.Unlock()
	if closing {
		closed, cancelClose := context.WithTimeout(context.Background(), browserMCPPasskeyCloseTimeout)
		defer cancelClose()
		auth.Close(closed)
		return errors.New("the page closed while its passkey authenticator was attached")
	}
	go k.run()
	return nil
}
