package main

import (
	"time"

	cef "github.com/jeffpierce/gormlin/internal/browser/cef"
	browserlibrary "github.com/jeffpierce/gormlin/internal/browser/library"
	"github.com/jeffpierce/gormlin/internal/seam"
)

func (b *browserWiring) routeEvent(ev cef.Event) {
	if ev.Kind == cef.EventFullscreen {
		b.mu.Lock()
		tab := b.tabs[ev.Handle]
		id := ""
		if tab != nil {
			id = tab.ID
		}
		rect := b.rendererRect
		b.mu.Unlock()
		state := "left"
		if ev.Fullscreen {
			state = "entered"
		}
		b.log.Info("browser page fullscreen", "module", "browser", "tab_id", id, "handle", ev.Handle, "requested_rect", [4]int32{rect.X, rect.Y, rect.W, rect.H}, "state", state, "cause", "cef_fullscreen_mode_change", "effect", "fullscreen_state_observed")
		return
	}
	if b.adapter != nil && b.browserWindowRetiring() { // a quit asking the pages still routes them
		return
	}
	if b.routeChromeEvent(ev) {
		return
	}
	if ev.Kind == cef.EventNativeNavigation {
		b.observeNativeNavigation(ev)
		return
	}
	if ev.Kind == cef.EventOpenLinkTab {
		b.openContextLinkTab(ev)
		return
	}
	if ev.Kind == cef.EventContextViewSource || ev.Kind == cef.EventContextSearchSelection {
		b.openContextMenuItemTab(ev)
		return
	}
	if ev.Kind == cef.EventSecureRefusal {
		b.observeSecureRefusal(ev)
		return
	}
	if ev.Kind >= cef.EventContextCopyImage && ev.Kind <= cef.EventContextClipboardResult {
		b.routeContextMenuEvent(ev)
		return
	}
	if b.adapter == nil {
		return
	}
	if ev.Kind == cef.EventBeforeClose {
		b.routeBeforeClose(ev)
		return
	}
	b.mu.Lock()
	tab := b.tabs[ev.Handle]
	if tab == nil {
		b.mu.Unlock()
		return
	}
	// A commit callback carries the key of the browser that produced it. When a
	// replacement already claimed this handle, that address or load error
	// describes a document the live tab never showed: it must not overwrite
	// the live tab's URL, GET replay basis or load error. Both keys must be valid to
	// judge: an unkeyed projection is not evidence of a replaced browser.
	if (ev.Kind == cef.EventAddress || ev.Kind == cef.EventLoadError) && tab.Key.Valid() && ev.Key.Valid() && ev.Key != tab.Key {
		tabID, tabKey := tab.ID, tab.Key.String()
		b.mu.Unlock()
		b.log.Info("browser tab commit discarded for replaced browser", "module", string(seam.ModuleBrowser),
			"receipt", true, "event", ev.Kind.String(), "tab_id", tabID, "handle", ev.Handle,
			"tab_key", tabKey, "event_key", ev.Key.String(), "cause", "stale_browser_key",
			"effect", "live_tab_state_left_unchanged")
		return
	}
	b.observation.Revision++
	b.observation.ObservedAt = time.Now().UTC()
	b.mu.Unlock()
	switch ev.Kind {
	case cef.EventCreated:
		b.mu.Lock()
		if ev.Handle == b.activeHandle {
			b.attached = true
			b.observation.NativeBrowserID = int(ev.NativeBrowserID)
		}
		tab.NativeBrowserID = int(ev.NativeBrowserID)
		tab.Key = ev.Key
		b.mu.Unlock()
		b.postState()
	case cef.EventAddress:
		visitor := b.historyVisitor()
		b.mu.Lock()
		// This document is the first real commit since any startup deferral: the
		// deferred claim is settled here, before the address is observed.
		b.retireDeferredOnCommitLocked(tab, ev)
		b.forgetFaviconOnOriginChangeLocked(tab, ev.Address)
		tab.URL = ev.Address
		tab.noteAddressReplayable(ev.Address, ev.PostReached)
		observeFinalHomeAddressLocked(tab, ev.Address)
		tab.LoadError, tab.loadErrorCode = "", 0
		if ev.Handle == b.activeHandle {
			b.url = ev.Address
			b.stateError = ""
		}
		historyReason, historyEntryID, historyRequestID := "", "", uint64(0)
		historyReason, historyEntryID, historyRequestID = b.recordHistoryAddressLocked(tab, ev.Address, visitor)
		b.startTabZoomReadLocked(tab, "navigation_commit")
		b.startTabBookmarkReadLocked(tab, "navigation_commit")
		b.mu.Unlock()
		if historyReason != "" {
			b.log.Info("browser history address observed", "module", string(seam.ModuleBrowser),
				"receipt", true, "reason", historyReason, "entry_id", historyEntryID,
				"native_request_id", historyRequestID, "target_url", secureLogURL(tab.Secure, ev.Address))
		}
		b.postState()
	case cef.EventLoadStart:
		b.mu.Lock()
		tab.privatePopupBlocked = false
		b.cancelFaviconReadLocked(tab)
		tab.faviconSource = ""
		tab.FaviconURL = cef.ReplaceFaviconAsset(tab.FaviconURL, nil)
		tab.LoadError, tab.loadErrorCode = "", 0
		if ev.Handle == b.activeHandle {
			b.stateError = ""
		}
		b.mu.Unlock()
		b.withdrawAppLinkPrompts("page_navigated", func(p pendingPagePrompt) bool { return p.handle == ev.Handle && p.popupID == 0 })
		b.postState()
	case cef.EventLoadingState:
		b.mu.Lock()
		tab.navCanGoBack, tab.navCanGoForward = ev.LoadingState.CanGoBack, ev.LoadingState.CanGoForward
		if ev.Handle == b.activeHandle {
			b.loading = ev.LoadingState.Loading
		}
		tab.Loading = ev.LoadingState.Loading
		if ev.Handle == b.activeHandle {
			b.canGoBack = ev.LoadingState.CanGoBack
			b.canGoForward = ev.LoadingState.CanGoForward
		}
		b.mu.Unlock()
		b.postState()
	case cef.EventLoadEnd:
		b.mu.Lock()
		b.startTabZoomReadLocked(tab, "load_end")
		b.mu.Unlock()
		b.postState()
	case cef.EventLoadError:
		b.mu.Lock()
		// A documented failure is a commit too: the startup deferral cannot wait
		// for an address that will not come.
		b.retireDeferredOnCommitLocked(tab, ev)
		report := b.applyLoadErrorLocked(tab, ev)
		b.mu.Unlock()
		b.logLoadError(ev, report)
		b.postState()
	case cef.EventTitle:
		b.mu.Lock()
		kept := b.observeTitleLocked(tab, ev)
		b.mu.Unlock()
		b.logHistoryTitleKept(kept)
		b.postState()
	}
	if !tab.Private && (ev.Kind == cef.EventAddress || ev.Kind == cef.EventTitle || ev.Kind == cef.EventLoadError) {
		b.queueLibraryEventSave()
	}
	b.forwardToolHostEvent(ev, tab.Private)
}

func (b *browserWiring) postState() {
	if b.router == nil {
		return
	}
	if b.browserWindowRetiring() { // a quit asking the pages still shows their prompts
		return
	}
	b.postMu.Lock()
	defer b.postMu.Unlock()
	owner := b.ownerSnapshot()
	b.mu.Lock()
	if b.observationChanged != nil {
		close(b.observationChanged)
	}
	b.observationChanged = make(chan struct{})
	if b.activeHandle != 0 && b.activeHandle != b.chrome.zoomSeenHandle {
		// Any tab activation path ends here: read the newly shown tab's zoom.
		b.chrome.zoomSeenHandle = b.activeHandle
		b.startTabZoomReadLocked(b.activeTabLocked(), "tab_activated")
	}
	// Locked helper captures the current epoch and exact target before launch.
	b.startTabBookmarkReadLocked(b.activeTabLocked(), "active_tab_address_unread")
	pageURL, pageTitle := b.publishedPageLocked()
	state := seam.BrowserStateEvent{
		Close:         b.closeStatus,
		CloseRevision: b.closeRevision,
		InputOwner:    owner,
		Attached:      b.attached, TargetID: b.targetID, Generation: b.generation,
		URL: pageURL, Title: pageTitle, Loading: b.loading,
		CanGoBack: b.canGoBack, CanGoForward: b.canGoForward,
		Observation: b.observationLocked(), Navigation: b.publishedNavigationLocked(b.lastNavigation),
		KeyboardShortcut: b.lastKeyboard,
		SourceProgress:   b.sourceProgressLocked(),
		Tabs:             b.tabSnapshotsLocked(), ActiveTabID: b.activeTabID,
		HistoryStatus:   b.historyStatus,
		History:         append([]seam.BrowserHistoryEntry(nil), b.history...),
		Bookmarks:       append([]seam.BrowserBookmark(nil), b.bookmarks...),
		Answers:         append([]seam.BrowserAnswerReference(nil), b.answers...),
		ExternalOpenSeq: b.externalOpenSeq,
	}
	state.BlockPopupsInPrivateTabs = b.privatePopupsBlocked != nil && b.privatePopupsBlocked()
	b.addChromeState(&state)
	stateError := b.stateError
	if stateError == "" {
		if tab := b.activeTabLocked(); tab != nil {
			stateError = b.publishedLoadErrorLocked(tab)
		}
	}
	if stateError == "" {
		stateError = b.privateExtensionNotice
	}
	if stateError != "" {
		state.Error = stateError
	}
	if !b.attached && b.reason != "" {
		state.Reason = b.reason
	}
	activeTab := b.activeTabLocked()
	secureActive := activeTab != nil && activeTab.Secure
	state.Secure = b.publishedSecureStatusLocked()
	b.mu.Unlock()
	state.SessionSave = b.sessionSaveStatus()
	b.reconcileCaptureExclusion(secureActive)
	if err := b.router.PostBrowserState(state); err != nil {
		if b.browserWindowRetiring() {
			b.log.Info("browser state post superseded by shell close", "module", string(seam.ModuleBrowser),
				"receipt", true)
			return
		}
		b.log.Error("browser state post failed", "module", string(seam.ModuleBrowser), "error", err.Error())
	}
}

func (b *browserWiring) refreshNavFlagsLocked() {
	tab := b.activeTabLocked()
	if tab == nil {
		b.canGoBack, b.canGoForward = false, false
		return
	}
	// This is deliberately memory-only. Native queue guards can need b.mu;
	// synchronous Host.Do here would deadlock behind such a guarded dispatch.
	b.canGoBack, b.canGoForward = tab.navCanGoBack, tab.navCanGoForward
}

func (b *browserWiring) RepostState() { b.postState() }

// recordHistoryAddressLocked is called only after an address callback has
// arrived. library.DecideVisit says whether it is a new visit: a Secure or
// Private tab records nothing (sign-in redirect hops included), and a fresh
// native visit is retained, including traversal and reload.
// visitor is the agent holding the input when the address was observed (historyVisitor), nil for a person.
func (b *browserWiring) recordHistoryAddressLocked(tab *browserTabState, address string, visitor *seam.BrowserActor) (string, string, uint64) {
	if tab == nil {
		return "", "", 0
	}
	requestID := tab.pendingHistoryRequest
	decision := browserlibrary.DecideVisit(browserlibrary.VisitTab{Secure: tab.Secure, Private: tab.Private,
		PendingKind: tab.pendingHistoryKind, FreshNavigation: tab.pendingHistoryNavigation, LastAddress: tab.lastHistoryAddress}, address)
	tab.pendingHistoryKind, tab.pendingHistoryRequest, tab.pendingHistoryNavigation = "", 0, false
	if !decision.Record {
		if decision.Reason == "address_duplicate" {
			return decision.Reason, tab.historyEntryID, requestID
		}
		return decision.Reason, "", requestID
	}
	entry := seam.BrowserHistoryEntry{ID: string(seam.NewOpaqueID()), URL: address, Title: tab.Title, ObservedAt: time.Now().UTC()}
	b.attributeVisitLocked(&entry, tab, visitor)
	b.history = append(b.history, entry)
	tab.historyEntryID = entry.ID
	tab.lastHistoryAddress = address
	b.historyStatus.Revision++
	return decision.Reason, entry.ID, requestID
}

func (b *browserWiring) updateHistoryTitleLocked(tab *browserTabState, title string) {
	if tab == nil || tab.historyEntryID == "" {
		return
	}
	for i := range b.history {
		if b.history[i].ID != tab.historyEntryID {
			continue
		}
		if b.history[i].Title != title {
			b.history[i].Title = title
			b.historyStatus.Revision++
		}
		return
	}
}
