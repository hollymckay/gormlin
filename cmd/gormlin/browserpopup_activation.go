package main

import (
	"context"
	"errors"
)

var errRestoreSelectionSuperseded = errors.New("restore selection superseded")

func (b *browserWiring) presentPopupActivation(ctx context.Context, a *browserPopupAdoption) error {
	err := b.restoreTabActivation(ctx, &a.activation, a)
	if errors.Is(err, errRestoreSelectionSuperseded) && b.popupAdoptionLive(a) {
		b.log.Info("browser popup tab presentation yielded selection", "module", "browser", "receipt", true,
			"tab_id", a.tabID, "browser_key", a.key.String(), "effect", "tab_retained_in_strip", "error", err)
		return nil
	}
	return err
}

func (b *browserWiring) popupAdoptionLive(a *browserPopupAdoption) bool {
	b.mu.Lock()
	tab := b.tabs[a.key.Handle()]
	live := tab != nil && tab.Key == a.key && tab.ID == a.tabID
	b.mu.Unlock()
	return live && !a.host.BrowserClosed(a.key)
}
