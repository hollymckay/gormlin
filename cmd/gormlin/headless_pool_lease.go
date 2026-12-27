package main

// headless_pool_lease.go covers browser lease reservation.

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jeffpierce/gormlin/internal/browser/cef"
	"github.com/jeffpierce/gormlin/internal/seam"
	"github.com/jeffpierce/gormlin/internal/tools"
)

// Dispatch runs one browser call on the calling operation's invisible browser,
// opening it on the operation's first call.
func (p *headlessBrowsers) Dispatch(ctx context.Context, call tools.ToolCall) (tools.ToolResult, error) {
	lease, err := p.lease(ctx)
	if err != nil {
		return tools.ToolResult{}, err
	}
	ctx = cef.WithAdditionalInputGuard(ctx, func() error {
		select {
		case <-lease.done:
			return errors.New("headless browser: owning operation ended before native effect")
		default:
			return nil
		}
	})
	return lease.family.Dispatch(ctx, call)
}

func (p *headlessBrowsers) lease(ctx context.Context) (*headlessLease, error) {
	execution := tools.ExecutionContextFrom(ctx)
	if execution.OperationID == "" || execution.OperationDone == nil {
		return nil, errors.New("headless browser: the call carries no operation identity or lifetime, so its browser could not be released")
	}
	p.mu.Lock()
	if lease, ok := p.leases[execution.OperationID]; ok {
		p.mu.Unlock()
		return p.waitLease(ctx, lease)
	}
	lease, err := p.reserveLocked(execution.OperationID, execution.OperationDone, ctx, false, nil)
	p.mu.Unlock()
	if err != nil {
		return nil, err
	}
	return p.waitLease(ctx, lease)
}

// reserve charges a stdio client's one browser to its session until exact
// native retirement. Creation runs under the client's lifetime, so no call's
// deadline ends it; the session, not this map, keeps the lease for later calls.
func (p *headlessBrowsers) reserve(session seam.OpaqueID, client context.Context) (*headlessLease, error) {
	return p.reserveBound(session, client, nil)
}

// reserveBound is reserve with the session's profile claim, which the lease
// owns from here: release closes it after the export, and a refused
// reservation closes it at once.
func (p *headlessBrowsers) reserveBound(session seam.OpaqueID, client context.Context, profile *browserMCPProfileClaim) (*headlessLease, error) {
	p.mu.Lock()
	lease, err := p.reserveLocked(session, client.Done(), client, true, profile)
	if err == nil {
		lease.tabLife, lease.endTabs = context.WithCancel(client)
	}
	p.mu.Unlock()
	if err != nil && profile != nil {
		profile.close()
	}
	return lease, err
}

// reserveLocked starts owner's creation under create; p.mu is held.
func (p *headlessBrowsers) reserveLocked(owner seam.OpaqueID, done <-chan struct{}, create context.Context, session bool, profile *browserMCPProfileClaim) (*headlessLease, error) {
	lease := &headlessLease{agent: browserEgressAgent(create), id: owner, ready: make(chan struct{}), released: make(chan struct{}), done: done, session: session, profile: profile}
	select {
	case <-done:
		return nil, lease.ended()
	default:
	}
	if p.chargedLocked() >= headlessMaxBrowsers {
		retained := p.chargedLocked()
		p.log.Info("headless browser pool full", "module", "browser", "receipt", true,
			"operation_id", owner, "retained", retained, "limit", headlessMaxBrowsers)
		return nil, fmt.Errorf("headless browser: %d browser reservations are still creating, open or closing; retry after one retires", retained)
	}
	started := time.Now()
	// Reserve before native admission. Every result, including an interrupted
	// first waiter, stays charged to this owner until exact retirement.
	p.leases[owner] = lease
	createCtx := cef.WithAdditionalInputGuard(create, func() error {
		select {
		case <-lease.done:
			return fmt.Errorf("headless browser: owning %s ended before creation", lease.owner())
		default:
			return nil
		}
	})
	lease.creation = p.open(createCtx, headlessBlankPage)
	p.workers += 2
	go p.publishLease(owner, lease, started)
	go p.release(owner, lease)
	return lease, nil
}

func (p *headlessBrowsers) waitLease(ctx context.Context, lease *headlessLease) (*headlessLease, error) {
	select {
	case <-lease.ready:
	case <-lease.done:
		return nil, lease.ended()
	case <-ctx.Done():
		observed, _ := lease.creation.Observe()
		var dispatch cef.DispatchObservation
		if ticket := lease.creation.Dispatch(); ticket != nil {
			dispatch, _ = ticket.Observe()
		}
		p.log.Info("headless browser creation wait ended", "module", "browser", "receipt", true,
			"browser_key", observed.Key.String(), "effect_started", dispatch.EffectStarted,
			"execution_claimed", dispatch.ExecutionClaimed, "terminal", observed.Terminal,
			"effect", lease.owner()+"_retains_creation_and_capacity", "cause", ctx.Err())
		return nil, fmt.Errorf("headless browser: creation wait ended; %s retains settlement: %w", lease.owner(), ctx.Err())
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	select {
	case <-lease.done:
		return nil, lease.ended()
	default:
	}
	if lease.session && lease.err != nil {
		// A new call cannot help with a store that cannot be read.
		if errors.Is(lease.err, errBrowserMCPSignInsKept) {
			return nil, fmt.Errorf("headless browser: open: %w", lease.err)
		}
		select {
		case <-lease.released:
			return nil, fmt.Errorf("headless browser: open: %w", lease.err)
		default:
			return nil, fmt.Errorf("headless browser: open: %w; this page is being closed and the next call opens a new one", lease.err)
		}
	}
	if lease.closing {
		return nil, errors.New("headless browser: the retained browser is closing; call again")
	}
	if lease.err != nil {
		return nil, fmt.Errorf("headless browser: open: %w", lease.err)
	}
	return lease, nil
}

// metadata is the lease's first page's latest native address and title.
func (l *headlessLease) metadata() cef.PageMetadata { return pageMetadata(l.creation)() }
