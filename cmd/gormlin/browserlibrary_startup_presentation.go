package main

import (
	"context"
	"fmt"
)

// ensureStartupPresentation witnesses the presentation of the tab the startup
// cursor selected. The retained owner survives a canceled startup waiter and
// never recreates tabs, but a cached native key alone is not authority to
// present: this stage installs it only while that exact tab is still active and
// still carries the selection captured alongside its key. A newer claimed
// ordinary selection on the same tab is resumed instead of overwritten, and a
// prompt or agent claim is never borrowed or replaced.
func (b *browserWiring) ensureStartupPresentation(ctx context.Context) error {
	if b.sessionSaveFenced() {
		return fmt.Errorf("startup presentation retained during close")
	}
	b.mu.Lock()
	tab := b.activeTabLocked()
	if tab == nil || b.adapter == nil {
		b.mu.Unlock()
		return nil
	}
	if !tab.Key.Valid() {
		b.mu.Unlock()
		return fmt.Errorf("startup presentation has no exact native key")
	}
	key, id, host, selected := tab.Key, tab.ID, b.adapter.host, tab.selection
	// promptScope and activeID are fixed when a selection is published; a
	// non-zero scope is another actor's claim, never this stage's to resume.
	candidate := selected != nil && selected.promptScope == 0 && selected.activeID == id
	b.mu.Unlock()
	resume := false
	if candidate {
		selected.activationMu.Lock()
		resume = selected.activation != nil && selected.activation.claimed && selected.activation.target == key
		selected.activationMu.Unlock()
	}
	b.persistence.mu.Lock()
	s := b.persistence.startupPresentation
	if s != nil && (s.activation == nil || s.activation.target != key) {
		s = nil // the retained owner belongs to a tab this stage did not select
	}
	if resume && selected == s {
		resume = false // the retained owner is that same claim; install it below
	}
	if !resume && s == nil {
		s = &browserTabRestoreState{host: host, activeID: id,
			activation: &browserRestoreActivation{target: key, targetID: id, claimed: true}}
		b.persistence.startupPresentation = s
	}
	b.persistence.mu.Unlock()
	if resume {
		b.log.Info("browser startup presentation resumed", "module", "browser", "receipt", true,
			"tab_id", id, "cause", "newer_ordinary_claim")
		return b.restoreSavedActivation(ctx, selected)
	}
	b.mu.Lock()
	current := b.tabs[key.Handle()]
	install := current != nil && current.Key == key && b.activeTabLocked() == current &&
		current.selection == selected && (selected == nil || selected == s)
	if install {
		current.selection = s
	}
	b.mu.Unlock()
	if !install {
		b.log.Warn("browser startup presentation superseded", "module", "browser", "receipt", true,
			"tab_id", id, "cause", "newer_tab_selection")
		return fmt.Errorf("startup presentation superseded by a newer tab selection")
	}
	return b.restoreSavedActivation(ctx, s)
}
