package main

// browser_mcp_passkey_save.go covers passkey persistence.

import (
	"context"
	"fmt"

	cef "github.com/jeffpierce/gormlin/internal/browser/cef"
)

// save reads the authenticator once, removes every credential past the
// profile's cap, and hands the kept set to the claim; a failed read writes
// nothing, and a credential is never evicted to make room.
func (k *headlessPasskeyKeeper) save(ctx context.Context) {
	passkeys, err := k.auth.Passkeys(ctx)
	if err != nil {
		if k.claim != nil {
			k.claim.passkeysSaved("export_failed", 0)
		}
		return
	}
	kept, refused := capBrowserMCPPasskeys(passkeys, k.known)
	removed := true
	for _, p := range refused {
		removed = k.auth.Remove(ctx, p.CredentialID) == nil && removed
	}
	if len(refused) > 0 && k.claim != nil {
		outcome := "cap_refused"
		if !removed {
			outcome = "cap_refused_remove_failed"
		}
		k.claim.passkeysSaved(outcome, len(refused))
	}
	if k.claim == nil {
		k.known = browserMCPPasskeyIDs(kept)
		return
	}
	outcome := k.claim.savePasskeys(ctx, kept)
	if outcome == "ok" {
		k.known = browserMCPPasskeyIDs(kept)
	}
	k.claim.passkeysSaved(outcome, len(kept))
}

// capBrowserMCPPasskeys keeps every known credential, then new ones in the
// authenticator's order until cef.PasskeyCap; the rest are refused.
func capBrowserMCPPasskeys(passkeys []cef.Passkey, known map[string]bool) (kept, refused []cef.Passkey) {
	for _, p := range passkeys {
		if known[string(p.CredentialID)] {
			kept = append(kept, p)
		}
	}
	for _, p := range passkeys {
		if known[string(p.CredentialID)] {
			continue
		}
		if len(kept) < cef.PasskeyCap {
			kept = append(kept, p)
		} else {
			refused = append(refused, p)
		}
	}
	return kept, refused
}

func browserMCPPasskeyIDs(passkeys []cef.Passkey) map[string]bool {
	ids := make(map[string]bool, len(passkeys))
	for _, p := range passkeys {
		ids[string(p.CredentialID)] = true
	}
	return ids
}

// loadPasskeys is the profile's last good sealed record; a failure leaves the record unreplaceable for this claim.
func (c *browserMCPProfileClaim) loadPasskeys() ([]cef.Passkey, error) {
	saved, err := c.passkeys.Load()
	if err != nil {
		c.log.Warn("browser MCP profile passkeys not restored", "module", "browser", "receipt", true, "profile", c.name,
			"outcome", "load_failed", "effect", "the session's browser calls are refused")
		return nil, fmt.Errorf("profile %q's saved passkeys were not restored", c.name)
	}
	return saved, nil
}

// passkeysAttached records the attach; only a page that holds the record's passkeys may replace it.
func (c *browserMCPProfileClaim) passkeysAttached(ok bool, count int) {
	c.mu.Lock()
	c.passkeysRestored = ok
	c.mu.Unlock()
	outcome := "ok"
	if !ok {
		outcome = "failed"
	}
	c.log.Info("browser MCP profile passkeys restored", "module", "browser", "receipt", true, "profile", c.name,
		"count", count, "outcome", outcome, "user_verification", c.userVerification)
}

// passkeysSaved logs one save's outcome and count, never a credential.
func (c *browserMCPProfileClaim) passkeysSaved(outcome string, count int) {
	c.log.Info("browser MCP profile passkeys saved", "module", "browser", "receipt", true, "profile", c.name,
		"count", count, "outcome", outcome, "effect_on_failure", "previous_sealed_passkeys_kept")
}

// browserMCPPasskeySave is one admitted snapshot; done receives its one outcome.
type browserMCPPasskeySave struct {
	passkeys []cef.Passkey
	done     chan string
}

// savePasskeys hands passkeys to the claim's one writer and waits for its
// outcome only until ctx ends. A save is admitted only while the claim is open
// and restored. At most one snapshot waits behind the running write: a newer
// save replaces it ("superseded"), so a stalled write holds one writer and two
// snapshots however many saves time out behind it, and the record is written
// in read order. The running writer holds the profile lock until it ends (close).
func (c *browserMCPProfileClaim) savePasskeys(ctx context.Context, passkeys []cef.Passkey) string {
	save := &browserMCPPasskeySave{passkeys: passkeys, done: make(chan string, 1)}
	c.mu.Lock()
	if c.closed || c.closeWanted || !c.passkeysRestored || ctx.Err() != nil {
		c.mu.Unlock()
		return "not_admitted"
	}
	if c.passkeyPending != nil {
		c.passkeyPending.done <- "superseded"
	}
	c.passkeyPending = save
	start := !c.passkeyWriting
	c.passkeyWriting = true
	c.mu.Unlock()
	if start {
		go c.writePasskeys()
	}
	select {
	case outcome := <-save.done:
		return outcome
	case <-ctx.Done():
		return "deadline_write_admitted"
	}
}

// writePasskeys is the claim's one writer: it writes the pending snapshot until none is left, then frees a profile whose close waited for it.
func (c *browserMCPProfileClaim) writePasskeys() {
	for {
		c.mu.Lock()
		next := c.passkeyPending
		c.passkeyPending = nil
		if next == nil {
			c.passkeyWriting = false
			release := c.closeWanted && !c.closed && !c.renaming && !c.totpWriting
			c.closed = c.closed || release
			c.mu.Unlock()
			if release {
				_ = c.holder.Close()
			}
			return
		}
		c.mu.Unlock()
		outcome := "ok"
		if err := c.passkeys.Save(next.passkeys); err != nil {
			outcome = "save_failed"
		}
		next.done <- outcome
	}
}

// retirePasskeys stops the keeper, saves the page's credentials once more and
// detaches the authenticator, all before release abandons the page or frees
// the claim; it is idempotent and a lease with no authenticator does nothing.
func (p *headlessBrowsers) retirePasskeys(lease *headlessLease) {
	p.mu.Lock()
	k := lease.passkeys
	p.mu.Unlock()
	if k == nil {
		return
	}
	k.once.Do(func() {
		ctx, cancel := context.WithTimeout(context.Background(), browserMCPPasskeyTimeout)
		defer cancel()
		close(k.stop)
		select {
		case <-k.done:
			k.save(ctx)
		case <-ctx.Done(): // the keeper's own save is still running; its admitted write holds the claim
		}
		closing, cancelClose := context.WithTimeout(context.Background(), browserMCPPasskeyCloseTimeout)
		defer cancelClose()
		k.auth.Close(closing)
	})
}
