package main

import (
	"context"
	"fmt"
)

// ensureStartupPresentation witnesses the presentation of the tab the startup
// cursor selected. The retained owner survives a canceled startup waiter and
// never recreates tabs, but a cached native key alone is not authority to
// present: this stage installs its own owner only while that exact tab is still
// active and still carries the selection captured alongside its key. Another
// ordinary selection of the tab (a person's click during startup) is driven to
// completion by that selection's own owner instead of being overwritten, and a
// prompt claim is never borrowed or replaced. The startup cursor's own restore
// owner is not another selection: it is replaced here exactly as before.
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
	// promptScope and activeID are fixed when a selection is created, so they
	// are read without its activation mutex; a non-zero scope is another
	// actor's claim, never this stage's to resume.
	foreign := selected != nil && selected != &b.tabRestore && selected.promptScope == 0 && selected.activeID == id
	b.mu.Unlock()
	b.persistence.mu.Lock()
	s := b.persistence.startupPresentation
	if s != nil && (s.activation == nil || s.activation.target != key) {
		s = nil // the retained owner belongs to a tab this stage did not select
	}
	if foreign && selected == s {
		foreign = false // the retained owner is that same selection; install it below
	}
	if !foreign && s == nil {
		s = &browserTabRestoreState{host: host, activeID: id,
			activation: &browserRestoreActivation{target: key, targetID: id, claimed: true}}
		b.persistence.startupPresentation = s
	}
	b.persistence.mu.Unlock()
	if foreign {
		b.log.Info("browser startup presentation resumed", "module", "browser", "receipt", true,
			"tab_id", id, "cause", "other_ordinary_selection")
		return b.restoreSavedActivation(ctx, selected)
	}
	b.mu.Lock()
	current := b.tabs[key.Handle()]
	install := current != nil && current.Key == key && b.activeTabLocked() == current &&
		current.selection == selected && (selected == nil || selected == s || selected == &b.tabRestore)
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
