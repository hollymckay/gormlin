package main

import (
	"context"
	"errors"
	"time"

	"github.com/jeffpierce/gormlin/internal/seam"
	"github.com/jeffpierce/gormlin/internal/tools"
	browsertools "github.com/jeffpierce/gormlin/internal/tools/browser"
)

// publishLease joins creation independently of the first tool-call waiter. A
// later call by the same owner observes this result, never another create.
func (p *headlessBrowsers) publishLease(operation seam.OpaqueID, lease *headlessLease, started time.Time) {
	defer p.workerRetired()
	o, err := lease.creation.Wait(context.Background())
	var page headlessPage
	if err == nil {
		page = p.page(lease.creation, o, operation)
		if !lease.session {
			if page.surface == nil {
				err = errSiteGateMissing
			} else {
				p.tellClosedForRules(page.surface)
				err = p.driveSites(page.surface, lease)
			}
		}
	}
	if err == nil {
		// A bound page gets its profile's cookies before ready admits any call; outside p.mu, because the restore crosses native and disk IO.
		err = p.restoreProfile(lease)
	}
	if err == nil {
		// Its authenticator too, with the profile's sealed passkeys; an unbound page's starts empty and stays in memory.
		err = p.attachPasskeys(lease)
	}
	p.mu.Lock()
	lease.pump = page.retired
	select {
	case <-lease.done:
		lease.closing = true
	default:
	}
	if p.leases[operation] != lease {
		lease.closing = true
	}
	lease.err = err
	handle := page.handle
	if err == nil && !lease.closing {
		lease.family = p.pageFamily(lease, page)
		// Started before ready closes, so the release finds a page that was given out.
		if bridge, ok := p.cookies(lease.creation); ok && lease.profile != nil {
			lease.profile.start(bridge)
		}
	}
	retained, closing := len(p.leases), lease.closing
	close(lease.ready)
	p.mu.Unlock()
	if err != nil || closing {
		p.closeWebAuthn(&lease.webauthn)
		lease.abandon.Do(lease.creation.Abandon)
		p.log.Warn("headless browser creation not available", "module", "browser", "receipt", true,
			"operation_id", operation, "browser_key", o.Key.String(), "effect_started", o.EffectStarted,
			"terminal", o.Terminal, "effect", "retain_reservation_until_native_retirement", "cause", err)
		return
	}
	p.log.Info("headless browser leased", "module", "browser", "receipt", true,
		"operation_id", operation, "handle", handle, "browser_key", o.Key.String(),
		"retained", retained, "elapsed_ms", time.Since(started).Milliseconds())
}

func (p *headlessBrowsers) pageFamily(lease *headlessLease, page headlessPage) *browsertools.Family {
	family := &browsertools.Family{
		AdmitMutation: func(ctx context.Context, _ string) (context.Context, error) {
			if err := lease.live(ctx); err != nil {
				return ctx, err
			}
			return ctx, page.alive()
		},
		Navigation: page.navigation, NewTab: page.newTab,
		Host: page.host, DOM: page.dom, Objects: p.objects, Policy: tools.TierPolicy{},
		Snapshots: p.readSnapshots(), Document: page.document,
	}
	if s := page.surface; s != nil {
		family.GuardFileNavigation = s.guardFileNavigation
		family.SiteBlocks = s.siteBlocks.take
	}
	return family
}

// release transfers the owner's end to the retained windowless cleanup driver,
// abandoning the ticket once. Five seconds is only a reporting bound, never
// capacity retirement: the reservation is freed after native retirement and
// the published page's pump have both been joined.
func (p *headlessBrowsers) release(operation seam.OpaqueID, lease *headlessLease) {
	defer p.workerRetired()
	select {
	case <-lease.done:
	case <-lease.creation.Retired():
	}
	p.mu.Lock()
	lease.closing = true
	var children []*headlessSibling
	for sib := range p.siblings {
		if sib.lease == lease {
			children = append(children, sib)
		}
	}
	p.mu.Unlock()
	if lease.endTabs != nil {
		lease.endTabs()
	}
	// The parent check shares p.mu with closing, so no sibling can miss this join.
	for _, sib := range children {
		p.closeSibling(sib)
	}
	for _, sib := range children {
		<-sib.released
	}
	// Every tab has closed, so no new download starts; a running save gets its wait beside the export.
	none := make(chan struct{})
	close(none)
	var idle <-chan struct{} = none
	if lease.profile != nil && lease.profile.store != nil {
		idle = lease.profile.store.Close()
	}
	storeWait := time.After(browserMCPStoreWait)
	// closing is set, so no call is admitted while the bound page's cookies are exported, and the page is abandoned only after.
	// The passkeys are saved and detached and the WebAuthn hook closed beside the cookie export, each bounded, so the page and the claim outlive all three.
	passkeysRetired, hookClosed := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(passkeysRetired)
		p.retirePasskeys(lease)
	}()
	go func() {
		defer close(hookClosed)
		p.closeWebAuthn(&lease.webauthn)
	}()
	p.exportProfile(lease)
	<-passkeysRetired
	<-hookClosed
	select {
	case <-idle:
	case <-storeWait:
	}
	lease.abandon.Do(lease.creation.Abandon)
	timer := time.NewTimer(5 * time.Second)
	defer timer.Stop()
	select {
	case <-lease.creation.Retired():
	case <-timer.C:
		o, _ := lease.creation.Observe()
		var closeErr error
		var closeStarted bool
		if o.Close != nil {
			c, _ := o.Close.Observe()
			closeErr, closeStarted = c.Error, c.EffectStarted
		}
		p.log.Warn("headless browser retirement not confirmed", "module", "browser", "receipt", true,
			"operation_id", operation, "browser_key", o.Key.String(), "creation_effect_started", o.EffectStarted,
			"close_effect_started", closeStarted, "effect", "browser_capacity_remains_reserved", "cause", errors.Join(o.Error, closeErr))
		<-lease.creation.Retired()
	}
	// Publication may still be completing when native retirement arrives.
	// Join it before reading pump, then join that page's event consumer.
	<-lease.ready
	if lease.pump != nil {
		<-lease.pump
	}
	p.mu.Lock()
	if p.leases[operation] == lease {
		delete(p.leases, operation)
	}
	select {
	case <-lease.done:
		delete(p.closedForRules, operation)
	default:
	}
	retained := len(p.leases)
	p.mu.Unlock()
	if lease.profile != nil {
		// Freed before released closes, so a reconnect after WaitRetired finds the profile free; a save still running keeps the lock.
		select {
		case <-idle:
			lease.profile.close()
		default:
			go func() {
				<-idle
				lease.profile.close()
			}()
		}
	}
	close(lease.released)
	o, _ := lease.creation.Observe()
	p.log.Info("headless browser reservation released", "module", "browser", "receipt", true,
		"operation_id", operation, "browser_key", o.Key.String(), "created", o.Created,
		"closed", o.Closed, "retained", retained)
}

func (p *headlessBrowsers) workerRetired() {
	p.mu.Lock()
	p.workers--
	close(p.changed)
	p.changed = make(chan struct{})
	p.mu.Unlock()
}

// WaitRetired joins all result publishers and operation cleanup owners after
// ordinary producers and the Host have retired. It never starts a close retry.
func (p *headlessBrowsers) WaitRetired(ctx context.Context) error {
	if p == nil {
		return nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	for {
		p.mu.Lock()
		pending, changed := p.workers, p.changed
		p.mu.Unlock()
		if pending == 0 {
			return nil
		}
		select {
		case <-changed:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}
