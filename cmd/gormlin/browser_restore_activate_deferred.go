package main

import (
	"context"
	"errors"
	"fmt"

	cef "github.com/jeffpierce/gormlin/internal/browser/cef"
	"github.com/jeffpierce/gormlin/internal/seam"
)

// activateDeferredTab issues the native load for the saved page a deferred
// startup restore registered on this tab, under the same selection authority the
// presentation that follows it uses. It is the only place that turns a
// deferredTabNavigation into a load: the queued ticket is retained on the
// deferred tuple, so a reentry observes that dispatch instead of issuing a
// second one, and only a dispatch the host proves never began is ever replaced.
//
// A dispatch this call issues is never retried here. An inherited ticket whose
// wait fails may be reissued at most once, and only when the host settled it
// with an error that proves no native effect began; a wait deadline alone, or a
// dispatch whose effect may have started, is not that proof.
//
// A prompt-owned selection (promptScope != 0) never loads: that page belongs to
// the person, and the saved tuple is carried forward for replay alone.
func (b *browserWiring) activateDeferredTab(ctx context.Context, host *cef.Host, key cef.BrowserKey, s *browserTabRestoreState) error {
	if s == nil || s.promptScope != 0 {
		return nil
	}
	if host == nil {
		return fmt.Errorf("deferred tab activation has no native host")
	}
	// lockedCheck is shared by the enqueue decision and the native guard, so the
	// page cannot change between them: exact key, still the active tab, the same
	// saved key, an ordinary (never secure or private) page, no replay canceled
	// underneath it, no hidden secure page, and ordinary work admitted. Enqueue
	// requires this selection (owned). The guard instead accepts whichever
	// ordinary selection holds the tab now, so a quick reselection that waits on
	// this ticket is not orphaned by a guard bound to the selection it replaced.
	// A reissue keeps the same rule but passes owned: it issues on the exact
	// selection's own authority, never a reselection's.
	// The caller holds b.mu.
	lockedCheck := func(d *deferredTabNavigation, owned bool) error {
		tab := b.tabs[key.Handle()]
		if tab == nil || tab.Key != key {
			return fmt.Errorf("deferred restore activation target retired: %w", errRestoreSelectionSuperseded)
		}
		if b.activeHandle != key.Handle() || (owned && tab.selection != s) ||
			(!owned && (tab.selection == nil || tab.selection.promptScope != 0)) {
			return fmt.Errorf("deferred restore activation selection changed: %w", errRestoreSelectionSuperseded)
		}
		if d.key != key {
			return fmt.Errorf("deferred restore activation saved key changed: %w", errRestoreSelectionSuperseded)
		}
		if tab.Secure || tab.Private {
			return fmt.Errorf("deferred restore activation refuses a secure or private page")
		}
		if tab.initialReplayCanceled {
			return errInitialTabIntentSuperseded
		}
		if err := b.secureHiddenLocked(key.Handle(), key); err != nil {
			return err
		}
		return b.admitOrdinaryMutationLocked(ctx)
	}
	// guardFor is the native guard for a load issued for this deferred tuple.
	// exact nil lets whichever ordinary selection owns the tab at native time
	// carry the dispatch out; an exact selection is required when this call is
	// reissuing on that selection's authority, so the load never runs under a
	// reselection's guard or native context.
	guardFor := func(d *deferredTabNavigation, exact *browserTabRestoreState) func() error {
		return func() error {
			b.mu.Lock()
			current := b.tabs[key.Handle()]
			var err error
			var owner *browserTabRestoreState
			switch {
			case current == nil || current.Key != key:
				err = fmt.Errorf("deferred restore activation target retired: %w", errRestoreSelectionSuperseded)
			case current.deferred != d:
				err = fmt.Errorf("deferred restore activation tuple superseded: %w", errRestoreSelectionSuperseded)
			case exact != nil && current.selection != exact:
				err = fmt.Errorf("deferred restore activation selection changed: %w", errRestoreSelectionSuperseded)
			default:
				if err = lockedCheck(d, exact != nil); err == nil {
					owner = current.selection
				}
			}
			b.mu.Unlock()
			if err != nil {
				return err
			}
			if owner.nativeGuard != nil {
				// The current selection's own authority runs outside b.mu: it is
				// the caller's guard, not browser state.
				return owner.nativeGuard()
			}
			return nil
		}
	}
	b.mu.Lock()
	tab := b.tabs[key.Handle()]
	if tab == nil || tab.Key != key {
		b.mu.Unlock()
		return fmt.Errorf("deferred restore activation target retired: %w", errRestoreSelectionSuperseded)
	}
	if b.activeHandle == key.Handle() && tab.selection == s && tab.deferred == nil {
		// This selection owns the tab and has nothing pending to load.
		b.mu.Unlock()
		return nil
	}
	d := tab.deferred
	if d == nil {
		b.mu.Unlock()
		return fmt.Errorf("deferred restore activation has no pending navigation: %w", errRestoreSelectionSuperseded)
	}
	if err := lockedCheck(d, true); err != nil {
		b.mu.Unlock()
		return err
	}
	// enqueue issues the load and retains its ticket on the tuple. Dispatch only
	// enqueues, so queueing under b.mu is safe and the caller's cef input guards
	// on ctx are preserved untouched. The caller holds b.mu.
	enqueue := func(exact *browserTabRestoreState) *cef.DispatchTicket {
		ticket := host.NavigateBrowser(ctx, key, d.url, guardFor(d, exact))
		d.ticket = ticket // retained here, replaced only by the rule above
		return ticket
	}
	ticket := d.ticket
	if deferredDispatchReplaceable(ticket) {
		ticket = nil
	}
	issued := ticket == nil
	if issued {
		ticket = enqueue(nil)
	}
	tabID, basis := tab.ID, d.basis
	b.mu.Unlock()
	if issued {
		if basis == "" {
			basis = replayCurrent
		}
		b.log.Info("browser deferred tab restore navigation issued", "module", string(seam.ModuleBrowser), "receipt", true,
			"tab_id", tabID, "browser_key", key.String(), "restore_basis", basis)
	}
	// The wait is outside b.mu and presentationMu. A waiter timeout leaves the
	// deferred tuple and its ticket exactly as they were for the next reentry.
	if _, err := ticket.Wait(ctx); err != nil {
		if !issued {
			if next := b.reissueInheritedDeferredTab(ctx, key, s, d, ticket, lockedCheck, enqueue); next != nil {
				if _, reErr := next.Wait(ctx); reErr != nil {
					return fmt.Errorf("deferred tab activation navigation: %w", reErr)
				}
				return nil
			}
		}
		return fmt.Errorf("deferred tab activation navigation: %w", err)
	}
	return nil
}

// reissueInheritedDeferredTab allows one enqueue after an inherited dispatch
// failed its wait, and only when the host settled it without effect (the one
// replaceable rule), the caller still has a valid context to issue under, and a
// fresh look under b.mu finds the exact key, tuple, ticket and selection with
// every guard intact. It returns nil when no reissue happened, so the caller
// reports the original wait failure; the failed ticket is never replayed and a
// dispatch this call issued is never passed here.
func (b *browserWiring) reissueInheritedDeferredTab(ctx context.Context, key cef.BrowserKey, s *browserTabRestoreState,
	d *deferredTabNavigation, failed *cef.DispatchTicket,
	lockedCheck func(*deferredTabNavigation, bool) error, enqueue func(*browserTabRestoreState) *cef.DispatchTicket) *cef.DispatchTicket {
	if failed == nil || ctx.Err() != nil || !deferredDispatchReplaceable(failed) {
		return nil
	}
	b.mu.Lock()
	current := b.tabs[key.Handle()]
	var err error
	switch {
	case current == nil || current.Key != key:
		err = fmt.Errorf("deferred restore activation target retired")
	case current.deferred != d:
		err = fmt.Errorf("deferred restore activation tuple superseded")
	case d.ticket != failed:
		err = fmt.Errorf("deferred restore activation dispatch superseded")
	case current.selection != s:
		err = fmt.Errorf("deferred restore activation selection changed")
	default:
		err = lockedCheck(d, true)
	}
	if err != nil {
		tabID := ""
		if current != nil && current.Key == key {
			tabID = current.ID
		}
		b.mu.Unlock()
		b.log.Warn("browser deferred tab restore navigation reissue refused", "module", string(seam.ModuleBrowser),
			"tab_id", tabID, "browser_key", key.String(), "cause", err)
		return nil
	}
	next := enqueue(s)
	tabID, basis := current.ID, d.basis
	b.mu.Unlock()
	if basis == "" {
		basis = replayCurrent
	}
	prior, _ := failed.Observe()
	b.log.Info("browser deferred tab restore navigation reissued", "module", string(seam.ModuleBrowser), "receipt", true,
		"tab_id", tabID, "browser_key", key.String(), "restore_basis", basis, "prior_error", prior.Error)
	return next
}

// deferredDispatchReplaceable is the one replacement rule for a retained
// dispatch: a later attempt may replace it only after Observe confirms the host
// settled with an error and either never started the effect or refused
// navigation in the main frame. A canceled waiter is not that proof.
func deferredDispatchReplaceable(ticket *cef.DispatchTicket) bool {
	if ticket == nil {
		return false
	}
	observed, _ := ticket.Observe()
	var notStarted *cef.NavigationNotStartedError
	return observed.Settled && observed.Error != nil && (!observed.EffectStarted || errors.As(observed.Error, &notStarted))
}
