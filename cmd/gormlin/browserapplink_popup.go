package main

import (
	"context"

	cef "github.com/jeffpierce/gormlin/internal/browser/cef"
	"github.com/jeffpierce/gormlin/internal/seam"
)

// A blank popup (window.open(), window.open('about:blank'), or one opened on a
// file) that its opener then points at another application's link, or whose
// only content was a download, never showed anything: its about:blank document
// carries the opener's origin. The popup (a tab adopted from the page, or a
// popup window) is closed and its opener shows. The link is the opener's, so
// it is offered on the opener's tab with the opener's origin; the download
// runs on (shim_download_keep.c). A popup that committed a document of its own
// is kept, and its link is that page's.

// What a blank popup was opened for; its opener shows for that cause.
const (
	causeAppLinkPopup  = "app_link_blank_popup"
	causeDownloadPopup = "download_blank_popup"
)

// blankPopup is a popup an app link or a download found, and what is done with it.
type blankPopup struct {
	decision, cause string
	openedFor       string
	anchor          cef.Handle // the tab an app link is offered on
	tabHandle       cef.Handle // the popup's own tab (adopted); 0 for a popup window
	tabID           string
	key             cef.BrowserKey
	browserID       int
	opener          cef.Handle
	openerTabID     string
}

// appLinkAnchor returns the tab the link is offered on.
func (b *browserWiring) appLinkAnchor(ev cef.Event) cef.Handle {
	if ev.AppLink.PopupHistory == cef.PopupHistoryNone {
		return ev.Handle
	}
	return b.settleBlankPopup(ev.Handle, ev.AppLink.Popup(), causeAppLinkPopup)
}

// settleBlankPopup decides, and logs, whether the popup is closed, and returns
// the tab its app link is offered on. The close runs off the event route.
func (b *browserWiring) settleBlankPopup(handle cef.Handle, popup cef.PagePopup, openedFor string) cef.Handle {
	b.mu.Lock()
	p := b.blankPopupLocked(handle, popup, openedFor)
	b.mu.Unlock()
	p.openedFor = openedFor
	b.log.Info("browser blank popup decided", "module", string(seam.ModuleBrowser), "receipt", true,
		"opened_for", openedFor, "decision", p.decision, "cause", p.cause, "popup_history", popup.History,
		"popup_browser_id", p.browserID, "popup_handle", p.tabHandle, "popup_tab_id", p.tabID,
		"opener_handle", p.opener, "opener_tab_id", p.openerTabID, "anchor_handle", p.anchor)
	if p.decision != "keep_popup" {
		work, finish, err := b.beginOrdinaryDriver(context.Background())
		if err == nil {
			b.startBrowserSettlement(func() { defer finish(); b.closeBlankPopup(work, p) })
		}
	}
	return p.anchor
}

// blankPopupLocked reads which popup it is and whether it is closed. handle is
// the popup's own tab when it was adopted as a tab, else its opener's tab.
// An app link needs a tab to be offered on; a download needs none, and its empty
// tab or window goes whether its opener's tab is still there or not.
// Caller holds b.mu.
func (b *browserWiring) blankPopupLocked(handle cef.Handle, popup cef.PagePopup, openedFor string) blankPopup {
	needsTab := openedFor == causeAppLinkPopup
	p := blankPopup{decision: "keep_popup", anchor: handle, browserID: popup.BrowserID, opener: handle}
	tab := b.tabs[handle]
	// By key: a tab we made ourselves (Ctrl+click) learns its browser ID only from a page, and a download never shows one.
	adopted := tab != nil && tab.Key.Valid() && tab.Key == popup.Browser
	if adopted {
		p.tabHandle, p.tabID, p.opener, p.key = handle, tab.ID, tab.openerHandle, tab.Key
	}
	opener := b.tabs[p.opener]
	if opener != nil && p.opener != 0 {
		p.openerTabID = opener.ID
	}
	switch {
	case popup.History != cef.PopupHistoryBlank:
		p.cause = popup.History // own_document, or unreadable: kept as its own
	case needsTab && tab == nil:
		p.cause = "event_tab_not_registered"
	case needsTab && p.openerTabID == "":
		p.cause = "opener_tab_gone"
	case adopted:
		p.decision, p.cause, p.anchor = "close_popup_tab", "never_committed_own_document", p.opener
	case b.popupLocked(int64(popup.BrowserID)) != nil && popup.Browser.Valid():
		p.decision, p.cause = "close_popup_window", "never_committed_own_document"
		// Native ingress epoch/token, not a current popup recaptured by ID.
		// Its Handle is the callback route/opener, not the standalone target.
		p.key = popup.Browser
	case b.popupLocked(int64(popup.BrowserID)) != nil:
		p.cause = "popup_native_identity_unavailable"
	default:
		p.cause = "popup_window_not_tracked"
	}
	return p
}

// appLinkPageLocked is the address of the page a link came from, and its popup
// window by native browser id (0 for the tab's own page). A popup window's
// link carries its opener's handle, so the opener's address would ask for, and
// store, the wrong site. A blank popup's link is its opener's. A popup window
// that is not tracked has no known site, and "" is not offered. Caller holds
// b.mu.
func (b *browserWiring) appLinkPageLocked(tab *browserTabState, link cef.AppLinkRequest) (string, int) {
	if link.PopupHistory == cef.PopupHistoryBlank || link.BrowserID == tab.NativeBrowserID {
		return tab.URL, 0
	}
	if popup := b.popupLocked(int64(link.BrowserID)); popup != nil {
		return popup.URL, link.BrowserID
	}
	return "", link.BrowserID
}

// withdrawPopupAppLinks drops a popup window's app-link prompts once it shows
// another site or has closed.
func (b *browserWiring) withdrawPopupAppLinks(ev cef.Event) {
	id := int(ev.Popup.BrowserID)
	switch ev.Kind {
	case cef.EventPopupClosed:
		b.withdrawAppLinkPrompts("popup_closed", func(p pendingPagePrompt) bool { return id != 0 && p.popupID == id })
	case cef.EventPopupAddress:
		site, _ := canonicalPageOrigin(ev.Popup.URL)
		b.withdrawAppLinkPrompts("popup_navigated", func(p pendingPagePrompt) bool {
			return id != 0 && p.popupID == id && p.prompt.Origin != site
		})
	}
}

// closeBlankPopup closes the popup. A popup tab that is showing first gives
// way to its opener, the page the person clicked on; it leaves nothing for
// Reopen closed tab, because it never showed a page.
func (b *browserWiring) closeBlankPopup(work context.Context, p blankPopup) {
	ctx, cancel := context.WithTimeout(withVisibilityCause(work, p.openedFor), popupTabTimeout)
	defer cancel()
	args := []any{"module", string(seam.ModuleBrowser), "receipt", true, "opened_for", p.openedFor, "decision", p.decision,
		"popup_browser_id", p.browserID, "popup_handle", p.tabHandle, "popup_tab_id", p.tabID,
		"opener_handle", p.opener, "opener_tab_id", p.openerTabID, "browser_key", p.key.String()}
	b.mu.Lock()
	var host *cef.Host
	if b.adapter != nil {
		host = b.adapter.host
	}
	showing := p.tabHandle != 0 && b.activeHandle == p.tabHandle
	b.mu.Unlock()
	if host == nil {
		b.log.Info("browser blank popup not closed", append(args, "reason", "browser_shutting_down",
			"effect", "host_shutdown_closes_it")...)
		return
	}
	if p.tabHandle == 0 {
		ticket := host.ClosePagePopupContext(ctx, p.key, p.browserID)
		observed, err := ticket.Wait(ctx)
		if !observed.Settled && ctx.Err() != nil {
			b.log.Info("browser blank popup dispatch still pending", append(args, "route", "popup_window",
				"outcome", "not_confirmed", "effect", "same_native_ticket_retained")...)
			observed, err = ticket.Wait(context.Background()) // settlement only; never a second close
		}
		if err != nil {
			outcome := "not_confirmed"
			if observed.Settled && !observed.EffectStarted {
				outcome = "not_started"
			}
			b.log.Warn("browser blank popup close failed", append(args, "effect", "empty_popup_window_may_stay_open",
				"outcome", outcome, "effect_started", observed.EffectStarted, "error", err)...)
			return
		}
		b.log.Info("browser blank popup close requested", append(args, "route", "popup_window",
			"outcome", "pending", "completion", "native_dispatch_only")...)
		return
	}
	if showing && p.openerTabID != "" {
		if err := b.switchTab(ctx, p.openerTabID); err != nil {
			b.log.Warn("browser blank popup opener not shown", append(args, "effect", "the_tab_beside_the_popup_shows_instead", "error", err)...)
		}
	}
	// The close only stands in the queue when this returns, and ctx ends then: it would be taken back before it began.
	closing := withVisibilityCause(context.Background(), p.openedFor)
	if _, err := b.requestBlankPopupClose(closing, p.key, p.tabID); err != nil {
		b.log.Warn("browser blank popup close failed", append(args, "effect", "empty_popup_tab_stays_open", "error", err)...)
		return
	}
	b.log.Info("browser blank popup close requested", append(args, "route", "tab", "opener_shown", showing,
		"outcome", "pending", "reopen_policy", "suppress_only_at_matching_native_close")...)
}
