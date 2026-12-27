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
// prompt claim or an agent's claim is neither borrowed nor replaced: this stage
// steps aside for it and returns, so the tab keeps that selection and its saved
// page untouched and startup still completes (persistence must begin; an owner
// this stage refuses can never be the reason the saved layout stops being
// written). The startup cursor's own restore owner is not another selection: it
// is replaced here exactly as before.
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
	key, id, host, selected := tab.Key, tab.ID, b.adapter.host, tab.selection
	// promptScope, activeID and agentClaim are fixed when a selection is created,
	// so they are read without its activation mutex. A non-zero scope is the
	// person's claim and an agent claim belongs to the operation that prepared
	// it; neither is this stage's to resume, replace or issue work for. That
	// decision needs no native identity, so it comes before the key is required.
	cause := startupYieldCause(selected, &b.tabRestore)
	foreign := cause == "" && selected != nil && selected != &b.tabRestore && selected.activeID == id
	b.mu.Unlock()
	if cause == "" && !key.Valid() {
		return fmt.Errorf("startup presentation has no exact native key")
	}
	if cause != "" {
		b.log.Info("browser startup presentation yielded", "module", "browser", "receipt", true,
			"tab_id", id, "browser_key", key.String(), "cause", cause,
			"effect", "that selection keeps the tab and its saved page; startup leaves both alone and finishes")
		return nil
	}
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
		// The resume marker makes the first publication re-check, under b.mu, that
		// this tab is still the active one: Y can take the screen while selected
		// still sits on the old tab, and a resume must not take that tab back.
		return b.startupActivationYield(b.restoreSavedActivation(withStartupResume(ctx), selected), id, "foreign_resume")
	}
	b.mu.Lock()
	current := b.tabs[key.Handle()]
	live := current != nil && current.Key == key && b.activeTabLocked() == current
	install := live && current.selection == selected && (selected == nil || selected == s || selected == &b.tabRestore)
	// A selection that claimed the tab while this stage was between locks is not
	// this stage's to overwrite either; step aside rather than wedge the stage.
	replacedCause := ""
	switch active := b.activeTabLocked(); {
	case live && !install && current.selection != selected:
		replacedCause = startupYieldCause(current.selection, &b.tabRestore)
		if replacedCause == "" && current.selection != nil && current.selection != s && current.selection != &b.tabRestore {
			replacedCause = "newer_ordinary_selection" // its own owner drives it
		}
	case !live && active != nil && active.Key != key && active.selection != nil:
		// Another tab holds the screen under a selection of its own.
		replacedCause = "newer_active_tab_selection"
	}
	if install {
		carryRestoreHideDebtLocked(s, current.selection)
		current.selection = s
	}
	b.mu.Unlock()
	if replacedCause != "" {
		b.log.Info("browser startup presentation yielded", "module", "browser", "receipt", true,
			"tab_id", id, "browser_key", key.String(), "cause", replacedCause,
			"effect", "a newer selection owns the screen between checks; startup leaves it and its saved page alone and finishes")
		return nil
	}
	if !install {
		b.log.Warn("browser startup presentation superseded", "module", "browser", "receipt", true,
			"tab_id", id, "cause", "newer_tab_selection")
		return fmt.Errorf("startup presentation superseded by a newer tab selection")
	}
	return b.startupActivationYield(b.restoreSavedActivation(ctx, s), id, "own_activation")
}

// startupYieldCause names why the startup stage must leave selected alone:
// a person's claim (promptScope) or an agent's (agentClaim, immutable once
// published). The startup cursor's own state, an absent selection and an
// ordinary selection are not claims and give "".
func startupYieldCause(selected, cursor *browserTabRestoreState) string {
	switch {
	case selected == nil || selected == cursor:
		return ""
	case selected.promptScope != 0:
		return "prompt_selection"
	case selected.agentClaim:
		return "other_agent_claim"
	}
	return ""
}
