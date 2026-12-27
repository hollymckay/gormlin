package main

import (
	"context"
)

// Called after native Reopen. This only presents the surviving current child;
// it does not resurrect tabs or replay interrupted creation/navigation/input.
func (b *browserWiring) resumeDeclinedPresentation() {
	b.resumeSecureContinuations() // actual native Reopen is complete before this F hook
	work, finish, err := b.beginOrdinaryDriver(context.Background())
	if err != nil {
		return
	}
	transferred := false
	defer func() {
		if !transferred {
			finish()
		}
	}()
	b.mu.Lock()
	tab := b.activeTabLocked()
	if tab == nil {
		b.mu.Unlock()
		b.restoreFinalTabIfNone(0, "quit_declined_without_survivor")
		return
	}
	if b.adapter == nil || !tab.Key.Valid() {
		b.mu.Unlock()
		return
	}
	s := &browserTabRestoreState{host: b.adapter.host, activeID: tab.ID,
		activation: &browserRestoreActivation{target: tab.Key, targetID: tab.ID, claimed: true}}
	carryRestoreHideDebtLocked(s, tab.selection)
	tab.selection = s
	b.mu.Unlock()
	transferred = true
	b.startBrowserSettlement(func() {
		defer finish()
		if err := b.restoreSavedActivation(work, s); err != nil {
			b.mu.Lock()
			if b.declinedSelectionCurrentLocked(s) {
				b.stateError = "The surviving page is open, but its presentation needs retry. Select its tab to retry."
			}
			b.mu.Unlock()
		}
		b.postState()
	})
}

// The retry notice belongs to the exact selection whose presentation failed.
// Another active tab, a newer owner of this key, or a newer selection of the
// same tab publishes its own state; writing the notice here would replace what
// that owner still shows.
func (b *browserWiring) declinedSelectionCurrentLocked(s *browserTabRestoreState) bool {
	if s == nil || s.activation == nil {
		return false
	}
	tab := b.activeTabLocked()
	return tab != nil && tab.ID == s.activeID && tab.Key == s.activation.target && tab.selection == s
}
