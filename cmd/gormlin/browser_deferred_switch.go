package main

// browser_deferred_switch.go -- the agent's switch_tab on a tab whose saved
// close-replay page has not committed yet.
//
// A Home navigation can own a tab's live child while a deferred replay holds
// the page the person saw (deferredTabNavigation). Selecting that tab makes the
// saved page the agent's destination, so the agent's own egress and site rules
// must hold for it first -- exactly as they would for a navigate. The tab seen
// here is stamped by value in the action's context, never on the tab: selection
// re-checks key and pending-replay pointer under b.mu and refuses a tab whose
// page was replaced in between. Tabs with nothing pending take the old path.

import (
	"context"
	"errors"

	cef "github.com/jeffpierce/gormlin/internal/browser/cef"
)

// browserDeferredSwitchKey holds browserDeferredSwitchStamp in the agent
// action's context. The zero value distinguishes the tool route from every
// other caller (strip, keyboard, toolbar), which select without a stamp.
type browserDeferredSwitchKey struct{}

// browserDeferredSwitchStamp is the immutable, exact tab switch_tab prepared:
// the live page key and the pending replay that owns the saved page, nil when
// the tab has none. deferredTabNavigation is never mutated after publication,
// so its pointer identity stays the authority across the wait.
type browserDeferredSwitchStamp struct {
	key      cef.BrowserKey
	deferred *deferredTabNavigation
}

// prepareDeferredSwitch applies the agent's destination and site rules to the
// saved page a switch is about to select, then stamps the exact tab it saw. A
// tab with no pending saved page needs neither: it already shows its document.
func (b *browserWiring) prepareDeferredSwitch(ctx context.Context, id string) (context.Context, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	b.mu.Lock()
	tab := b.tabByIDLocked(id)
	if tab == nil {
		b.mu.Unlock()
		return ctx, errors.New("browser tab not found")
	}
	key, d, secure, private := tab.Key, tab.deferred, tab.Secure, tab.Private
	b.mu.Unlock()
	if d == nil {
		return context.WithValue(ctx, browserDeferredSwitchKey{}, browserDeferredSwitchStamp{key: key}), nil
	}
	if !key.Valid() || d.key != key {
		return ctx, errors.New("browser tab changed before its saved page could be shown")
	}
	if secure || private {
		return ctx, errors.New("browser: the agent may not reopen a saved page in a secure or private tab")
	}
	if err := b.checkAgentDestination(ctx, d.url); err != nil {
		return ctx, err
	}
	if err := b.driveSiteTabExact(ctx, key, "switch_tab"); err != nil {
		return ctx, err
	}
	b.log.Info("browser deferred tab switch prepared", "module", "browser", "receipt", true,
		"action", "switch_tab", "tab_id", id, "page_key", key.String())
	return context.WithValue(ctx, browserDeferredSwitchKey{}, browserDeferredSwitchStamp{key: key, deferred: d}), nil
}

// checkDeferredSwitchLocked refuses a selection whose prepared tab changed
// underneath it: another live page, or a different (or no longer pending) saved
// page that no rule above checked. No stamp means the caller is not the agent's
// switch_tab route and the tab is selected as before. Caller holds b.mu.
func (b *browserWiring) checkDeferredSwitchLocked(ctx context.Context, target *browserTabState) error {
	if ctx == nil {
		return nil
	}
	stamp, ok := ctx.Value(browserDeferredSwitchKey{}).(browserDeferredSwitchStamp)
	if !ok {
		return nil
	}
	if target == nil {
		return errors.New("browser tab not found")
	}
	if target.Key != stamp.key || target.deferred != stamp.deferred {
		b.log.Warn("browser deferred tab switch refused", "module", "browser", "receipt", true,
			"action", "switch_tab", "tab_id", target.ID, "cause", "tab_changed")
		return errors.New("browser tab changed before its saved page could be shown")
	}
	return nil
}
