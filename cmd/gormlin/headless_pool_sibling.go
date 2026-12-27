package main

// headless_pool_sibling.go covers sibling page lifetime.

import (
	"context"
	"errors"
	"fmt"
	"sync"

	"github.com/jeffpierce/gormlin/internal/browser/cef"
)

// headlessSibling is a further page of one lease's owner, in its parent
// page's request context. It is charged to the pool from openSibling until its
// exact native retirement and its page pump have both been joined.
type headlessSibling struct {
	lease    *headlessLease
	creation headlessCreation     // the retained creation and retirement result
	url      string               // the requested URL, loaded only after the hook is attached
	webauthn headlessWebAuthnSlot // attached before navigation and ready, closed before abandon
	ready    chan struct{}        // closed once publication has settled
	released chan struct{}        // closed once retirement has freed the charge
	close    chan struct{}        // closed by closeSibling
	shut     sync.Once
	abandon  sync.Once
	page     headlessPage // set before ready closes, when published
	err      error
	closing  bool // protected, like page and err, by headlessBrowsers.mu
}

// openSibling starts a page for lease's owner in parent's request context;
// parent nil is the lease's first page. Only a live, published page of this
// same lease is a parent, and only while its owner and ctx's call are live.
func (p *headlessBrowsers) openSibling(ctx context.Context, lease *headlessLease, parent *headlessSibling, url string) (*headlessSibling, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if err := lease.live(ctx); err != nil {
		return nil, err
	}
	from, parentEnd, err := p.siblingParentLocked(lease, parent)
	if err != nil {
		return nil, err
	}
	if p.chargedLocked() >= headlessMaxBrowsers {
		p.log.Info("headless browser pool full", "module", "browser", "receipt", true,
			"operation_id", lease.id, "retained", p.chargedLocked(), "limit", headlessMaxBrowsers, "sibling", true)
		return nil, fmt.Errorf("headless browser: %d browser reservations are still creating, open or closing; retry after one retires", p.chargedLocked())
	}
	sib := &headlessSibling{lease: lease, url: url, ready: make(chan struct{}), released: make(chan struct{}), close: make(chan struct{})}
	// Charged before native admission; creation runs under the owner's
	// lifetime, so no call deadline ends it, and admission rechecks the parent.
	p.siblings[sib] = struct{}{}
	createCtx := cef.WithAdditionalInputGuard(context.WithoutCancel(ctx), func() error {
		select {
		case <-lease.done:
			return fmt.Errorf("headless browser: owning %s ended before creation", lease.owner())
		case <-parentEnd:
			return errors.New("headless browser: the parent page closed before its sibling was created")
		default:
			return nil
		}
	})
	sib.creation = p.sibling(createCtx, from, url)
	p.workers += 2
	go p.publishSibling(sib)
	go p.releaseSibling(sib)
	return sib, nil
}

// siblingParentLocked is the parent's creation and the signal that it has
// begun to close; p.mu is held.
func (p *headlessBrowsers) siblingParentLocked(lease *headlessLease, parent *headlessSibling) (headlessCreation, <-chan struct{}, error) {
	if parent == nil {
		select {
		case <-lease.ready:
		default:
			return nil, nil, errors.New("headless browser: the parent page is still opening")
		}
		if lease.closing || lease.err != nil || lease.pump == nil {
			return nil, nil, errors.New("headless browser: the parent page is not open")
		}
		return lease.creation, lease.creation.Retired(), nil
	}
	if parent.lease != lease {
		return nil, nil, errors.New("headless browser: the parent page belongs to another owner")
	}
	select {
	case <-parent.ready:
	default:
		return nil, nil, errors.New("headless browser: the parent page is still opening")
	}
	if _, charged := p.siblings[parent]; !charged || parent.closing || parent.err != nil || parent.page.retired == nil {
		return nil, nil, errors.New("headless browser: the parent page is not open")
	}
	return parent.creation, parent.close, nil
}

// publishSibling joins creation independently of any waiter, then attaches
// the page's WebAuthn hook and only after it loads the requested URL, both
// before ready; a failed attach or navigation fails publication.
func (p *headlessBrowsers) publishSibling(sib *headlessSibling) {
	defer p.workerRetired()
	o, err := sib.creation.Wait(context.Background())
	if err == nil {
		ctx, cancel := pageAttachContext(sib.lease.done, sib.close)
		err = p.attachWebAuthn(ctx, "sibling", sib.creation, &sib.webauthn, &sib.closing)
		cancel()
	}
	if err == nil && sib.url != headlessBlankPage {
		err = p.navigateSibling(sib, o)
	}
	p.mu.Lock()
	select {
	case <-sib.lease.done:
		sib.closing = true
	case <-sib.close:
		sib.closing = true
	default:
	}
	sib.err = err
	if err == nil && !sib.closing {
		page := p.page(sib.creation, o, sib.lease.id)
		page.metadata = pageMetadata(sib.creation)
		sib.page = page
	}
	closing := sib.closing
	close(sib.ready)
	p.mu.Unlock()
	if err != nil || closing {
		p.closeWebAuthn(&sib.webauthn)
		sib.abandon.Do(sib.creation.Abandon)
		p.log.Warn("headless browser sibling not available", "module", "browser", "receipt", true,
			"operation_id", sib.lease.id, "browser_key", o.Key.String(), "effect_started", o.EffectStarted,
			"effect", "retain_reservation_until_native_retirement", "cause", err)
	}
}

// navigateSibling loads sib's requested URL within headlessSiblingNavigateTimeout, refused once its owner ends or it is closed.
func (p *headlessBrowsers) navigateSibling(sib *headlessSibling, opened cef.AgentCreationObservation) error {
	ctx, cancel := context.WithTimeout(context.Background(), headlessSiblingNavigateTimeout)
	defer cancel()
	ctx = cef.WithAdditionalInputGuard(ctx, func() error {
		select {
		case <-sib.lease.done:
			return fmt.Errorf("headless browser: owning %s ended before navigation", sib.lease.owner())
		case <-sib.close:
			return errors.New("headless browser: the sibling page closed before navigation")
		default:
			return nil
		}
	})
	if err := p.navigate(ctx, sib.creation, opened, sib.url); err != nil {
		return fmt.Errorf("the sibling page's requested address was not loaded: %w", err)
	}
	return nil
}

// releaseSibling frees the charge only after exact native retirement and the
// published page's pump have both been joined; no wait deadline frees it.
func (p *headlessBrowsers) releaseSibling(sib *headlessSibling) {
	defer p.workerRetired()
	select {
	case <-sib.lease.done:
	case <-sib.close:
	case <-sib.creation.Retired():
	}
	p.closeSibling(sib)
	// Marking closing prevents new attachments while we join any admitted one.
	p.closeWebAuthn(&sib.webauthn)
	sib.abandon.Do(sib.creation.Abandon)
	<-sib.creation.Retired()
	<-sib.ready
	if sib.page.retired != nil {
		<-sib.page.retired
	}
	p.mu.Lock()
	delete(p.siblings, sib)
	retained := p.chargedLocked()
	p.mu.Unlock()
	close(sib.released)
	o, _ := sib.creation.Observe()
	p.log.Info("headless browser sibling released", "module", "browser", "receipt", true,
		"operation_id", sib.lease.id, "browser_key", o.Key.String(), "retained", retained)
}

// waitSibling is the published page; a ctx end is an error and never frees the charge.
func (p *headlessBrowsers) waitSibling(ctx context.Context, sib *headlessSibling) (headlessPage, error) {
	select {
	case <-sib.ready:
	case <-ctx.Done():
		return headlessPage{}, fmt.Errorf("headless browser: sibling creation wait ended; %s retains settlement: %w", sib.lease.owner(), ctx.Err())
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if sib.err != nil {
		return headlessPage{}, fmt.Errorf("headless browser: open sibling: %w", sib.err)
	}
	// The owner's end and native retirement are read here, not left to releaseSibling's later mark.
	select {
	case <-sib.lease.done:
		return headlessPage{}, sib.lease.ended()
	case <-sib.creation.Retired():
		return headlessPage{}, errors.New("headless browser: the sibling page has retired")
	default:
	}
	if sib.closing || sib.lease.closing {
		return headlessPage{}, errors.New("headless browser: the sibling page is closing")
	}
	return sib.page, nil
}

// closeSibling closes exactly this page, marked closing under p.mu before it
// returns so no later wait publishes it; released reports its retirement.
func (p *headlessBrowsers) closeSibling(sib *headlessSibling) {
	p.mu.Lock()
	sib.closing = true
	p.mu.Unlock()
	sib.shut.Do(func() { close(sib.close) })
}
