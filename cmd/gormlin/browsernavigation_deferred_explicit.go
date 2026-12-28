package main

// browsernavigation_deferred_explicit.go -- who owns the saved page a restored
// tab still holds unloaded when an explicit navigation is admitted.
//
// An explicit command supersedes that saved page, but only the host's answer
// says whether it did: a dispatch the host proves never began (queue_full,
// host_unavailable, a pre-start cancellation, or the retained path's
// native_dispatch_rejected) changed nothing, so the saved page must remain
// loadable. The record is therefore kept during dispatch, its own activation is
// blocked by initialReplayCanceled under b.mu, and the outcome settles the
// claim. The deferred tuple's pointer identity is the authority throughout: a
// tuple that committed, was replaced or was retired by another command is never
// resurrected, and the last proven refusal restores activation only for the
// exact key and tuple it blocked.
//
// Invariant behind the counter: initialReplayCanceled with a non-nil deferred
// tuple exists only while at least one claim is in flight (every path that set
// it before also dropped the tuple), so pendingExplicit reaching zero is the
// proof that no admitted command can still take effect on that tuple.

import (
	"context"

	cef "github.com/jeffpierce/gormlin/internal/browser/cef"
	"github.com/jeffpierce/gormlin/internal/seam"
)

// deferredExplicitNavigation is one admitted explicit command's claim on the
// saved page a tab holds unloaded. pendingExplicit is counted on the tuple
// itself, under b.mu, so concurrent commands cannot restore activation while
// another may still take effect.
type deferredExplicitNavigation struct {
	key cef.BrowserKey
	d   *deferredTabNavigation
}

// claimNavigationIntents is the admitted-command step that owns the intents
// bound to key: the snapshotted key, never a fresh handle lookup. An unknown
// action dispatches nothing and consumes nothing. A tab with no saved page gets
// the original supersede unchanged; a tab holding one keeps the record and
// leaves with a claim to settle once the host answers.
func (b *browserWiring) claimNavigationIntents(ctx context.Context, action string, key cef.BrowserKey, retained *retainedTabNavigation) *deferredExplicitNavigation {
	if !browserActionNavigates(action) {
		return nil
	}
	b.mu.Lock()
	explicit := b.beginDeferredExplicitLocked(key)
	if explicit == nil {
		// begin claims every saved page the tab holds, so nothing deferred is
		// removed here and no save is owed; only the replay flags change.
		b.supersedeInitialTabNavigationLocked(key)
	}
	if retained == nil && navigationCause(ctx) != "final_tab_home" {
		b.supersedeFinalHomeLocked(key)
	}
	b.mu.Unlock()
	return explicit
}

// beginDeferredExplicitLocked blocks the saved page's own activation for the
// duration of one admitted command. Caller holds b.mu.
func (b *browserWiring) beginDeferredExplicitLocked(key cef.BrowserKey) *deferredExplicitNavigation {
	if !key.Valid() {
		return nil
	}
	tab := b.tabs[key.Handle()]
	if tab == nil || tab.Key != key {
		return nil
	}
	d := tab.deferred
	if d == nil {
		return nil
	}
	d.pendingExplicit++
	tab.initialReplayCanceled = true
	return &deferredExplicitNavigation{key: key, d: d}
}

// navigationRefusedBeforeEffect is the only proof that an explicit command
// changed nothing: the host's own settlement of a refusal before execution.
// effect_interrupted is never proof even with EffectStarted false: a waiter
// that gave up before settlement (cef DispatchTicket.Wait) reports it while the
// queued request may still run. Unlisted codes are uncertain.
//
// The input-owner refusals qualify only in their pre-effect form. Both
// checkInputGuard (input_owner_rejected) and checkNativeInput's readiness check
// (native_input_owner_unavailable, cef input_owner.go) run at the top of each
// navigation callback, before shim_load_url or the history/reload/stop call, so
// the saved page has nothing to be superseded by. The same
// native_input_owner_unavailable code with EffectStarted true comes from
// applying an owner label (cef SetInputOwnerContext), which is not navigation
// and stays uncertain through the effectStarted guard above.
func navigationRefusedBeforeEffect(errorCode string, effectStarted bool) bool {
	if effectStarted {
		return false
	}
	switch errorCode {
	case "queue_full", "shutting_down", "host_unavailable", "cancelled_before_start", "dispatch_timeout",
		"native_dispatch_rejected", "input_owner_rejected", "native_input_owner_unavailable",
		"no_history", cef.RendererGoneCode:
		return true
	}
	return false
}

// settleNavigationIntents resolves one claim once the host answered. noEffect
// is a refusal proven to have started nothing.
func (b *browserWiring) settleNavigationIntents(explicit *deferredExplicitNavigation, noEffect bool) {
	if explicit == nil {
		return
	}
	b.mu.Lock()
	retired := b.endDeferredExplicitLocked(explicit, noEffect)
	b.mu.Unlock()
	if retired {
		b.queueLibraryEventSave()
	}
}

// endDeferredExplicitLocked restores or retires the tuple this claim blocked.
// A proven refusal restores activation only while it is the last claim and the
// same key and tuple are still there; success and uncertainty retire the saved
// page, because the tab may now be showing (or may later show) another one.
// Caller holds b.mu.
func (b *browserWiring) endDeferredExplicitLocked(ex *deferredExplicitNavigation, noEffect bool) bool {
	tab := b.tabs[ex.key.Handle()]
	if tab == nil || tab.Key != ex.key || tab.deferred != ex.d {
		// The tuple committed, was replaced, or another command already
		// settled it: this claim neither restores nor retires anything.
		return false
	}
	if ex.d.pendingExplicit > 0 {
		ex.d.pendingExplicit--
	}
	if noEffect {
		if ex.d.pendingExplicit > 0 {
			b.log.Debug("browser deferred tab saved page stays blocked", "module", string(seam.ModuleBrowser),
				"tab_id", tab.ID, "browser_key", ex.key.String(), "cause", "another_explicit_navigation_pending",
				"pending_explicit", ex.d.pendingExplicit)
			return false
		}
		tab.initialReplayCanceled = false
		b.log.Info("browser deferred tab saved page retained after refused navigation", "module", string(seam.ModuleBrowser),
			"receipt", true, "tab_id", tab.ID, "browser_key", ex.key.String(),
			"cause", "explicit_navigation_refused_before_native_effect", "pending_explicit", ex.d.pendingExplicit)
		return false
	}
	tab.deferred, tab.initialReplayAccepted, tab.initialReplayCanceled = nil, false, true
	b.log.Info("browser deferred tab saved page superseded by explicit navigation", "module", string(seam.ModuleBrowser),
		"receipt", true, "tab_id", tab.ID, "browser_key", ex.key.String(), "cause", "explicit_navigation_settled")
	return true
}
