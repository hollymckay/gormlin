package main

import (
	"context"
	"errors"

	cef "github.com/jeffpierce/gormlin/internal/browser/cef"
)

// Native close is already a terminal fact. Successor presentation has its own
// retained result and cannot hold the close reconciler or claim a loaded page.
func (b *browserWiring) presentClosedSuccessor(ctx context.Context, s *browserTabRestoreState, source string) {
	err := b.restoreSavedActivation(ctx, s)
	key := s.activation.target
	b.mu.Lock()
	tab := b.tabs[key.Handle()]
	current := b.activeHandle == key.Handle() && tab != nil && tab.Key == key && tab.ID == s.activeID
	// A successful restore leaves this exact selection owning the tab. A newer
	// owner that claimed it since keeps that ownership: this stale successor
	// neither reports a failure on the tab nor moves keyboard focus onto it.
	selected := current && tab.selection == s
	visible := b.stageVisible
	if selected && err != nil {
		b.stateError = "The surviving page is open, but its presentation failed. Select its tab to retry."
	}
	skipCause := ""
	if err == nil && !selected {
		skipCause = "successor_browser_not_current"
		if tab != nil && tab.Key == key && tab.ID == s.activeID && tab.selection != s {
			skipCause = "selection_replaced_before_focus"
		}
	}
	b.mu.Unlock()
	if err != nil && !selected {
		b.log.Info("browser successor presentation error yielded", "module", "browser", "receipt", true,
			"source", source, "tab_id", s.activeID, "browser_key", key.String(), "cause", "successor_selection_not_current")
	} else if err != nil {
		b.log.Warn("browser surviving tab presentation retained", "module", "browser", "receipt", true,
			"source", source, "tab_id", s.activeID, "browser_key", key.String(), "effect", "survivor_not_shown_no_native_close_replay")
	} else if selected {
		ctx = cef.WithAdditionalInputGuard(ctx, b.successorSelectionGuard(s, key))
		_ = b.focusNativeTab(ctx, s.host, key.Handle(), s.activeID, source+".active_close_successor", visible)
	} else {
		b.log.Info("browser successor focus yielded", "module", "browser", "receipt", true,
			"source", source, "tab_id", s.activeID, "browser_key", key.String(), "cause", skipCause)
	}
	b.postState()
}

// successorSelectionGuard repeats the successor's own claim at the native focus
// boundary. Keyboard ownership moves only while this exact selection still
// presents the tab, never on a newer owner's turn. It reads memory only, so it
// is safe where the native effect checks it immediately before focus.
func (b *browserWiring) successorSelectionGuard(s *browserTabRestoreState, key cef.BrowserKey) func() error {
	return func() error {
		b.mu.Lock()
		defer b.mu.Unlock()
		tab := b.tabs[key.Handle()]
		if tab == nil || tab.Key != key || tab.ID != s.activeID || b.activeHandle != key.Handle() || tab.selection != s {
			return errors.New("browser successor selection superseded")
		}
		return nil
	}
}
