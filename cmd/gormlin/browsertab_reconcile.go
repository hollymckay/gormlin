package main

import (
	"context"
	"time"

	cef "github.com/jeffpierce/gormlin/internal/browser/cef"
	"github.com/jeffpierce/gormlin/internal/seam"
)

// reconcileClosedTabLocked is the only tab-state transition for a native
// BeforeClose. The caller holds presentationMu. Host.Close may acknowledge
// BeforeClose before fan-out processes it, or may time out before it arrives;
// whichever path gets here first removes the tab and presents its successor.
func (b *browserWiring) reconcileClosedTabLocked(handle cef.Handle, source string) (bool, error) {
	return b.reconcileClosedTabExactLocked(handle, cef.BrowserKey{}, source)
}

func (b *browserWiring) reconcileClosedTabExactLocked(handle cef.Handle, expected cef.BrowserKey, source string) (bool, error) {
	work, finish, workErr := b.beginOrdinaryDriver(context.Background())
	transferred := false
	defer func() {
		if finish != nil && !transferred {
			finish()
		}
	}()
	retiring := b.browserWindowTearingDown() || b.sessionSaveFenced()
	b.mu.Lock()
	retiring = retiring || b.shuttingDown
	tab := b.tabs[handle]
	if tab == nil || (expected.Valid() && tab.Key != expected) {
		b.mu.Unlock()
		return false, nil
	}
	b.reconcileHomeSettlementLocked(tab)
	b.cancelFaviconReadLocked(tab)
	tab.FaviconURL = cef.ReplaceFaviconAsset(tab.FaviconURL, nil)
	tab.faviconSource = ""
	closed := freezeCloseReplayLocked(tab)
	closed.homeIntent, closed.adoption, closed.creation = nil, nil, nil
	closed.selection = nil
	closed.reuseIntent = nil
	closed.homeSettlement, closed.homePrompt = nil, nil
	wasActive := b.activeHandle == handle
	for i, candidate := range b.tabOrder {
		if candidate == handle {
			closed.reopenSlot = i + 1
			break
		}
	}
	if !closed.Secure && !closed.Private && !b.omitReopenLocked(tab) {
		b.persistence.reopenSequence++
		closed.reopenOrder = b.persistence.reopenSequence
		closed.closedAt, closed.closeCause = time.Now().UTC(), b.closeCauseLocked(tab, source)
		b.insertClosedSnapshotLocked(closed)
	}
	delete(b.tabs, handle)
	if closed.Secure {
		if b.adapter != nil {
			b.adapter.host.ForgetSecureCapture(handle)
		}
		b.secureTabRemoved("secure_tab_closed") // ends the session when it was the last
	}
	removedIndex := -1
	for i, candidate := range b.tabOrder {
		if candidate == handle {
			removedIndex = i
			b.tabOrder = append(b.tabOrder[:i], b.tabOrder[i+1:]...)
			break
		}
	}
	var next *browserTabState
	if wasActive {
		// Prefer the tab this one was opened from, else the preceding sibling,
		// or the new first tab when closing the leftmost one. This is the same
		// order shown in the tab strip.
		if len(b.tabOrder) > 0 {
			nextIndex := removedIndex - 1
			for i, candidate := range b.tabOrder {
				if candidate == tab.openerHandle {
					nextIndex = i
				}
			}
			if nextIndex < 0 {
				nextIndex = 0
			}
			if nextIndex >= len(b.tabOrder) {
				nextIndex = len(b.tabOrder) - 1
			}
			next = b.tabs[b.tabOrder[nextIndex]]
		}
		b.activeHandle, b.activeTabID = 0, ""
		b.url, b.title, b.loading = "", "", false
		b.canGoBack, b.canGoForward = false, false
		b.observation.NativeBrowserID = 0
		b.attached = next != nil
		if next != nil {
			b.activeHandle, b.activeTabID = next.Handle, next.ID
			b.url, b.title, b.loading = next.URL, next.Title, next.Loading
			b.observation.NativeBrowserID = next.NativeBrowserID
			b.reason, b.stateError = "", ""
			b.refreshNavFlagsLocked()
		} else {
			// An unsolicited native close of the final child has no surviving
			// handle to navigate; the caller opens a Home tab in its place.
			// Explicit close never gets here: it navigates the final child Home.
			b.reason = "browser native child closed"
			b.stateError = "The last Browser tab closed outside the tab control. Opening a Home tab."
			if closed.Secure {
				b.reason = "secure_session_retiring"
				b.stateError = "Closing the secure session. Home opens only after its native profile has retired."
			}
		}
	}
	b.observation.Revision++
	b.observation.ObservedAt = time.Now().UTC()
	remainingTabs := len(b.tabOrder)
	nextTabID := ""
	if next != nil {
		nextTabID = next.ID
	}
	var presentation *browserTabRestoreState
	var successorHide cef.BrowserKey
	var successorHideID, successorStage, successorCause string
	if wasActive && next != nil && b.adapter != nil && b.adapter.host != nil {
		// The surviving tab takes a fresh selection even when this close is
		// fenced: the hide the closed tab still owed crosses onto it, so a quit
		// the person then declines (Stay) presents the survivor instead of
		// leaving that browser visible with no owner. Only dispatch needs an
		// admitted ordinary work epoch; a fenced close retains the same state
		// for Stay to inherit, without claiming the survivor is attached.
		s := &browserTabRestoreState{host: b.adapter.host, activeID: next.ID,
			activation: &browserRestoreActivation{target: next.Key, targetID: next.ID, claimed: true}}
		successorHide, successorHideID = b.successorRestoreHideDebtLocked(tab, next)
		if successorHide.Valid() {
			s.hideKey, s.hideID = successorHide, successorHideID
		}
		next.selection = s
		b.attached = false
		b.reason, b.stateError = "browser_successor_presentation_pending", "The surviving page is open. Its presentation is pending."
		if !retiring && workErr == nil {
			presentation, successorStage = s, "dispatched"
		} else {
			successorStage, successorCause = "retained_for_stay", "close_fenced_before_presentation"
			if retiring {
				successorCause = "window_retiring"
			}
		}
	}
	b.mu.Unlock()
	closeAttrs := []any{"module", string(seam.ModuleBrowser), "receipt", true,
		"source", source, "tab_id", closed.ID, "native_handle", handle,
		"was_active", wasActive, "next_tab_id", nextTabID, "remaining_tabs", remainingTabs}
	if successorStage != "" {
		closeAttrs = append(closeAttrs, "successor_presentation", successorStage)
	}
	if successorCause != "" {
		closeAttrs = append(closeAttrs, "successor_presentation_cause", successorCause)
	}
	if successorHide.Valid() {
		closeAttrs = append(closeAttrs, "successor_hide_key", successorHide.String(), "successor_hide_id", successorHideID,
			"successor_hide_cause", "unresolved_hide_obligation")
	}
	b.log.Info("browser tab native close reconciled", closeAttrs...)
	b.webmcpTabClosed(handle)
	if !wasActive || next == nil || retiring {
		return true, nil
	}
	if presentation != nil {
		transferred = true
		b.startBrowserSettlement(func() { defer finish(); b.presentClosedSuccessor(work, presentation, source) })
	}
	return true, nil
}

// successorRestoreHideDebtLocked names the browser the closing tab's pending
// presentation still owed a hide for, but only while that browser is still the
// live tab it named and is not the successor inheriting the debt. That browser
// is the one on screen the closed tab never hid; without an owner it could
// stay visible while the survivor is shown. Only the closing tab's own
// selection supplies it: an inactive successor's selection passed its debt on
// when the closing tab was selected, so reading it again would resurrect a
// paid obligation. Caller holds b.mu.
func (b *browserWiring) successorRestoreHideDebtLocked(closing, successor *browserTabState) (cef.BrowserKey, string) {
	prior := closing.selection
	if prior == nil || !prior.hideKey.Valid() || prior.hideID == "" {
		return cef.BrowserKey{}, ""
	}
	hidden := b.tabs[prior.hideKey.Handle()]
	if hidden == nil || hidden.Key != prior.hideKey || hidden.ID != prior.hideID {
		return cef.BrowserKey{}, "" // the debt names a browser that is no longer live
	}
	if hidden == successor {
		return cef.BrowserKey{}, "" // the tab being presented is never its own hide
	}
	return prior.hideKey, prior.hideID
}

// browserWindowRetiring: the shell has accepted its close (or is gone). Until
// then the window is live, including while a quit asks the pages, and its
// state is still routed and posted so a page that asks can be answered.
func (b *browserWiring) browserWindowRetiring() bool {
	if b.adapter == nil || b.adapter.host == nil {
		return false
	}
	select {
	case <-b.adapter.host.WindowClosing():
		return true
	case <-b.adapter.host.WindowClosed():
		return true
	default:
		return false
	}
}

// Windows and Linux ask the pages before the shell accepts Close. Preserve the
// logical session during that phase too; WindowClosing/Closed fence later work.
func (b *browserWiring) browserWindowTearingDown() bool {
	if b.adapter == nil || b.adapter.host == nil {
		return false
	}
	if b.adapter.host.WindowClosePending() {
		return true
	}
	select {
	case <-b.adapter.host.WindowClosing():
		return true
	case <-b.adapter.host.WindowClosed():
		return true
	default:
		return false
	}
}
