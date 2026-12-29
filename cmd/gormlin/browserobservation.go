package main

import (
	"github.com/jeffpierce/gormlin/internal/browser/cef"
	"github.com/jeffpierce/gormlin/internal/seam"
	"strconv"
	"strings"
	"time"
)

func (b *browserWiring) observeNativeNavigation(ev cef.Event) {
	n := ev.Native
	if n == nil {
		return
	}
	// IO-thread callbacks can have no handle. A shell asset still names its
	// origin, while an initial frame_created has neither a URL nor a handle.
	// Never guess which tab owns that native ID before a handle-bearing event.
	if shellHandle, ok := b.sh.CEFShellHandle(); ok && ev.Handle == shellHandle {
		b.log.Debug("browser native observation outside content target", "module", "browser",
			"reason", "shell_handle", "handle", ev.Handle, "native_browser_id", n.BrowserID,
			"phase", n.Phase)
		return
	}
	// Gormlin's own chrome://extensions browser is no tab and no stray.
	if n.Flags&cef.NativeFlagExtensionControl != 0 {
		b.log.Debug("browser native observation outside content target", "module", "browser",
			"reason", "extension_control_browser", "handle", ev.Handle, "native_browser_id", n.BrowserID,
			"phase", n.Phase)
		return
	}
	if n.Phase == cef.NativeDocumentError && n.Flags&cef.NativeFlagMainFrame != 0 && b.siteGate != nil {
		b.siteGate.mainPageFailed(int(n.BrowserID), n.URL)
	}
	if n.Phase == cef.NativeDocumentCreated {
		b.endFindOnNewDocument(ev.Handle)
	}
	historyReason, historyEntryID, historyRequestID := "", "", uint64(0)
	var visitor *seam.BrowserActor // read before b.mu, and only for a main-frame address that can record a visit
	if n.Phase == cef.NativeAddressChange && n.Flags&cef.NativeFlagMainFrame != 0 && n.URL != "" {
		visitor = b.historyVisitor()
	}
	b.mu.Lock()
	// Resource callbacks can outlive browser destruction. They carry the
	// immutable native browser ID; never route them by the current UI slot.
	tab := b.historyTabForNativeLocked(ev.Handle, n.BrowserID)
	activeHandleEvent := ev.Handle != 0 && ev.Handle == b.activeHandle
	resourceMatchesActive := ev.Handle == 0 && tab != nil && tab.Handle == b.activeHandle &&
		b.observation.NativeBrowserID != 0 && int(n.BrowserID) == b.observation.NativeBrowserID
	preAttachment := !b.attached
	if tab != nil && tab.NativeBrowserID != 0 && int(n.BrowserID) != tab.NativeBrowserID {
		expectedBrowserID := tab.NativeBrowserID
		b.mu.Unlock()
		b.log.Warn("browser native observation target rejected", "effect", "native_event_ignored_for_the_wrong_browser", "module", "browser",
			"reason", "native_browser_id_mismatch", "handle", ev.Handle,
			"native_browser_id", n.BrowserID, "expected_browser_id", expectedBrowserID,
			"phase", n.Phase)
		return
	}
	if tab == nil {
		reason := "inactive_tab"
		switch {
		case tab == nil && ev.Handle == 0 && strings.HasPrefix(strings.ToLower(n.URL), "gormlin://shell/"):
			reason = "shell_origin"
		case ev.Handle == 0 && tab == nil:
			reason = "unbound_io_callback"
		case tab == nil && preAttachment:
			reason = "pre_attachment_unowned_handle"
		case tab == nil:
			reason = "unowned_handle"
		}
		b.mu.Unlock()
		// A new tab's first native callbacks (frame/before-browse) arrive before
		// createTab has registered its handle. The tab exists; only those early
		// observations are unattributed, so this is a Debug decision, not a failure.
		b.log.Debug("browser native observation outside active target", "module", "browser",
			"reason", reason, "handle", ev.Handle, "native_browser_id", n.BrowserID,
			"phase", n.Phase, "pre_attachment", preAttachment)
		return
	}
	if activeHandleEvent {
		// The handle-bearing callback is the only safe place to establish a
		// newly active tab's immutable browser ID. Do not retain an ID from
		// the tab that was active before this one.
		if tab.NativeBrowserID == 0 {
			tab.NativeBrowserID = int(n.BrowserID)
		}
		b.observation.NativeBrowserID = tab.NativeBrowserID
	}
	if n.Flags&cef.NativeFlagMainFrame != 0 {
		if n.Phase == cef.NativeAddressChange && tab.pendingHistoryNavigation && n.URL != "" {
			historyReason, historyEntryID, historyRequestID = b.recordHistoryAddressLocked(tab, n.URL, visitor)
		}
		switch n.Phase {
		case cef.NativeBeforeBrowse:
			tab.pendingHistoryKind, tab.pendingHistoryRequest = "", n.RequestID
			tab.pendingHistoryNavigation = true
			switch {
			case cef.NativeTransitionIsTraversal(n.Transition):
				tab.pendingHistoryKind = "traversal"
			case cef.NativeTransitionIsReload(n.Transition):
				tab.pendingHistoryKind = "reload"
			}
		case cef.NativeAddressChange, cef.NativeDocumentError:
			// EventAddress normally consumes this first. If that event was
			// dropped, fence the native classification here rather than letting
			// a later unrelated navigation inherit it.
			if tab.pendingHistoryNavigation && (tab.pendingHistoryRequest == n.RequestID || n.RequestID == 0) {
				tab.pendingHistoryKind, tab.pendingHistoryRequest = "", 0
				tab.pendingHistoryNavigation = false
			}
		}
	}
	if n.Phase == cef.NativeDocumentCreated {
		// The previous document's title is not this document's; observations
		// report it unknown until the title callback arrives.
		tab.titlePending = true
	}
	if !activeHandleEvent && !resourceMatchesActive {
		secure := tab.Secure
		b.mu.Unlock()
		if historyReason != "" {
			b.log.Info("browser background history address observed", "module", "browser", "receipt", true,
				"entry_id", historyEntryID, "reason", historyReason, "native_request_id", historyRequestID,
				"target_url", secureLogURL(secure, n.URL))
			b.queueLibraryEventSave()
			b.postState()
		}
		return
	}
	b.observation.Revision++
	b.observation.ObservedAt = time.Now().UTC()
	b.observation.NativeEvent = string(n.Phase)
	b.observation.NativeFrameID = n.FrameID
	b.observation.NativeRequestID = ""
	if n.RequestID != 0 {
		b.observation.NativeRequestID = strconv.FormatUint(n.RequestID, 10)
	}
	b.observation.RequestStatus = int(n.Status)
	// HTTP status belongs to this callback, not to a navigation command or
	// the page as a whole. Zero is unspecified and is omitted on the wire.
	b.observation.HTTPStatus = int(n.HTTPStatus)
	if n.Phase == cef.NativeDocumentCreated {
		b.observation.DocumentRevision++
	}
	revision, documentRevision, titlePending := b.observation.Revision, b.observation.DocumentRevision, tab.titlePending
	targetID, generation, secure := b.targetID, b.generation, tab.Secure
	b.mu.Unlock()
	if historyReason != "" {
		b.log.Info("browser history address observed", "module", string(seam.ModuleBrowser),
			"receipt", true, "reason", historyReason, "entry_id", historyEntryID,
			"native_request_id", historyRequestID, "target_url", secureLogURL(secure, n.URL))
		b.queueLibraryEventSave()
	}
	b.log.Info("browser native observation", "module", "browser", "receipt", true,
		"target_id", targetID, "generation", generation, "revision", revision,
		"document_revision", documentRevision, "title_pending", titlePending, "phase", n.Phase,
		"handle", ev.Handle, "pre_attachment", preAttachment,
		"native_browser_id", n.BrowserID, "native_frame_id", n.FrameID,
		"native_request_id", strconv.FormatUint(n.RequestID, 10),
		"request_status", n.Status, "native_http_status", n.HTTPStatus,
		"http_status_observed", n.HTTPStatus > 0,
		"truncated", n.Truncated, "association", "not_correlated")
	b.postState()
}

func (b *browserWiring) historyTabForNativeLocked(handle cef.Handle, browserID int64) *browserTabState {
	if tab := b.tabs[handle]; tab != nil {
		return tab
	}
	for _, tab := range b.tabs {
		if tab != nil && int64(tab.NativeBrowserID) == browserID {
			return tab
		}
	}
	return nil
}
