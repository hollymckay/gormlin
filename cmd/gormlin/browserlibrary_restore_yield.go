package main

import (
	"context"
	"errors"
)

// startupResumeKey marks a context whose restoreSavedActivation call resumes a
// selection some other owner published (the startup stage finishing it after
// chat first paint). A resumed selection is not a new request to show its tab:
// if the tab is no longer the logical active one, a newer selection has taken
// the screen and the resume must not take it back.
type startupResumeKey struct{}

func withStartupResume(ctx context.Context) context.Context {
	return context.WithValue(ctx, startupResumeKey{}, true)
}

// startupYieldBeforeClaimLocked decides, at the first publication of s under
// b.mu, whether the publication would take the screen from a selection that
// owns it now. It returns the tab ID on screen and the cause, or "" when s may
// publish. The startup cursor steps aside for a foreign selection on the tab on
// screen; a resumed foreign selection steps aside once its tab is no longer
// active. An ordinary switch made exactly this claim itself and still takes the
// tab. Caller holds b.mu.
func (b *browserWiring) startupYieldBeforeClaimLocked(ctx context.Context, s *browserTabRestoreState, target *browserTabState) (activeID, cause string) {
	active := b.tabs[b.activeHandle]
	if active != nil {
		activeID = active.ID
	}
	switch {
	case s == &b.tabRestore:
		if active != nil && active.Handle != target.Handle && active.selection != nil && active.selection != s {
			return activeID, "active_tab_selection_owned_before_claim"
		}
	case ctx.Value(startupResumeKey{}) != nil:
		if b.activeHandle != target.Handle {
			return activeID, "resumed_selection_no_longer_active"
		}
	}
	return activeID, ""
}

// startupActivationYield makes a restoreSavedActivation result that lost its
// claim mid-wait benign for the startup stage: errRestoreSelectionSuperseded
// (wrapped by whichever step noticed) means a newer selection owns the tab, so
// that owner keeps it and the stage finishes so persistence begins. Every other
// error, geometry supersession and cancellation included, is returned.
func (b *browserWiring) startupActivationYield(err error, tabID, source string) error {
	if err == nil || !errors.Is(err, errRestoreSelectionSuperseded) {
		return err
	}
	b.log.Info("browser startup presentation yielded", "module", "browser", "receipt", true,
		"tab_id", tabID, "cause", "selection_superseded", "source", source,
		"effect", "a newer selection owns the tab; startup leaves it alone and finishes")
	return nil
}
