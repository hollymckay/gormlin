package main

import (
	"errors"
	cef "github.com/jeffpierce/gormlin/internal/browser/cef"
)

var errInitialTabIntentSuperseded = errors.New("initial tab navigation intent superseded")

// Registration precedes the first requested GET. Keep its accepted replay
// intent until a real nonblank address arrives, without calling it observed.
func (b *browserWiring) acceptInitialTabNavigation(key cef.BrowserKey, url string) {
	b.mu.Lock()
	if tab := b.tabs[key.Handle()]; tab != nil && tab.Key == key && !tab.initialReplayCanceled && tab.initialReplayURL == "" {
		tab.initialReplayURL, tab.initialReplayAccepted = url, true
	}
	b.mu.Unlock()
}

func (b *browserWiring) initialTabNavigationGuard(key cef.BrowserKey) func() error {
	return func() error {
		b.mu.Lock()
		defer b.mu.Unlock()
		tab := b.tabs[key.Handle()]
		if tab == nil || tab.Key != key || tab.initialReplayCanceled {
			return errInitialTabIntentSuperseded
		}
		return nil
	}
}

// supersedeInitialTabNavigationLocked drops the registration-time replay
// intent for whichever tab still owns the handle under the exact key that
// issued it, so a replacement incarnation keeps its own intent. A deferred
// navigation belongs to that same intent and goes with it. The caller holds
// b.mu and decides whether the removal needs a save; the bool reports that
// deferred record was removed.
func (b *browserWiring) supersedeInitialTabNavigationLocked(key cef.BrowserKey) bool {
	if !key.Valid() {
		return false
	}
	tab := b.tabs[key.Handle()]
	if tab == nil || tab.Key != key {
		return false
	}
	removed := tab.deferred != nil
	tab.deferred = nil
	tab.initialReplayAccepted, tab.initialReplayCanceled = false, true
	return removed
}

// retireDeferredOnCommitLocked releases this tab's deferred navigation once a
// real document for the same key commits, or its load fails for a cause that
// is not the cancellation of the navigation being deferred. A blank address
// and ERR_ABORTED mean the deferred navigation is still the only page that
// asked for this tab, so it stays. The ticket is not mutated here, and no
// accepted replay copy is created: the deferred record simply stops being
// authoritative. The caller holds b.mu.
func (b *browserWiring) retireDeferredOnCommitLocked(tab *browserTabState, ev cef.Event) {
	if tab == nil || tab.deferred == nil || !ev.Key.Valid() || ev.Key != tab.Key || ev.Key != tab.deferred.key {
		return
	}
	if b.tabs[ev.Handle] != tab {
		return
	}
	address := ""
	switch ev.Kind {
	case cef.EventAddress:
		address = ev.Address
	case cef.EventLoadError:
		if ev.LoadError.Code == netErrAborted {
			return
		}
		address = ev.LoadError.URL
	default:
		return
	}
	if address == "" || address == "about:blank" {
		return
	}
	tab.deferred = nil
}
