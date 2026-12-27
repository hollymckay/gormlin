package main

// browser_mcp_profile_session.go covers profile lease lifetime.

import (
	"context"
	"errors"
)

// close frees the profile for the next connection, or leaves that to a save, passkey write or TOTP write still running; it is idempotent.
func (c *browserMCPProfileClaim) close() {
	c.stopSaving()
	c.mu.Lock()
	if c.renaming || c.passkeyWriting || c.totpWriting {
		c.closeWanted = true
		c.mu.Unlock()
		return
	}
	closed := c.closed
	c.closed = true
	// A page never given out held nothing a kill could lose, so the mark this claim made goes.
	unused := !c.given && !c.final && c.madeMark
	c.mu.Unlock()
	if !closed {
		if unused {
			c.unmark()
		}
		_ = c.holder.Close()
	}
}

func browserMCPProfileOutcome(err error) string {
	if err != nil {
		return "failed"
	}
	return "ok"
}

// restoreProfile runs a bound lease's restore under its own bound and the owner's lifetime; an unbound lease restores nothing.
func (p *headlessBrowsers) restoreProfile(lease *headlessLease) error {
	if lease.profile == nil {
		return nil
	}
	bridge, ok := p.cookies(lease.creation)
	if !ok {
		return errors.New("the page has no cookie bridge for its bound profile")
	}
	ctx, cancel := context.WithTimeout(context.Background(), browserMCPProfileRestoreTimeout)
	defer cancel()
	stop := make(chan struct{})
	defer close(stop)
	go func() {
		select {
		case <-lease.done:
			cancel()
		case <-stop:
		}
	}()
	return lease.profile.restore(ctx, bridge)
}

// exportProfile saves a bound lease's published page before release abandons
// it; a page that never published, or one still publishing, is not read.
func (p *headlessBrowsers) exportProfile(lease *headlessLease) {
	if lease.profile == nil {
		return
	}
	select {
	case <-lease.ready:
	default:
		return
	}
	p.mu.Lock()
	published := lease.err == nil && lease.pump != nil
	p.mu.Unlock()
	bridge, ok := p.cookies(lease.creation)
	if !published || !ok {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), browserMCPProfileExportTimeout)
	defer cancel()
	lease.profile.export(ctx, bridge)
}

// headlessCookies is the production bridge lookup: the creation's own ticket when it carries one.
func headlessCookies(creation headlessCreation) (headlessCookieBridge, bool) {
	bridge, ok := creation.(headlessCookieBridge)
	return bridge, ok
}
