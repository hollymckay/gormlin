//go:build windows || darwin || linux

package cef

// app_link.go -- a page that sends a frame to another application's link
// (linear://, mailto:, zoommtg://) keeps its page. Chromium has no loader for
// such a scheme: left alone, the navigation fails with ERR_UNKNOWN_URL_SCHEME
// and, in the main frame, the error page replaces the site. Native code
// (shim_app_link.c) asks here at on_before_browse and cancels the navigation;
// the host receives EventAppLink and offers the registered application. The
// engine then reports ERR_ABORTED for the cancelled navigation, which
// IsAppLink lets a consumer tell from a failed load. The same link opened in
// a new tab or window creates no tab or window (on_before_popup asks first)
// and is offered on the opener's tab.

/*
#include "shim.h"
*/
import "C"

import "strings"

// EventAppLink is a cancelled navigation to another application's link.
// Go-only: never a SHIM_EV code. Handle is the owning tab (the opener tab for
// a page popup), or 0 when the browser has no tab.
const EventAppLink EventKind = 63

// AppLinkRequest is the link a page asked for. URL is the whole address: it
// can carry tokens, so it is handed to the operating system and never logged.
// NewWindow is a link the page opened in a new tab or window (target=_blank,
// window.open); no tab or window was created for it. BrowserID is the native
// browser that asked (the opener's for NewWindow). PopupHistory is set when
// that browser is a popup navigating its main frame (PopupHistory* values).
type AppLinkRequest struct {
	URL          string
	UserGesture  bool
	MainFrame    bool
	NewWindow    bool
	BrowserID    int
	PopupHistory string
	Profile      PagePermissionProfile
}

// PagePopup is a popup the engine reports by its native browser. Browser is
// that browser's epoch and token; its Handle is the event's.
type PagePopup struct {
	BrowserID int
	History   string // PopupHistory* values
	Browser   BrowserKey
}

// Popup is the browser that asked, as the popup it may be.
func (r AppLinkRequest) Popup() PagePopup {
	return PagePopup{BrowserID: r.BrowserID, History: r.PopupHistory, Browser: r.Profile.Browser}
}

// What a popup's session history says when its main frame asks for an app
// link or its download has begun (shim_popup_history.c). A blank popup never committed a document of
// its own: its about:blank document carries its opener's origin.
const (
	PopupHistoryNone       = ""             // not a popup, or not its main frame
	PopupHistoryBlank      = "blank"        // only about:blank, or nothing
	PopupHistoryOwn        = "own_document" // an address other than about:blank
	PopupHistoryUnreadable = "unreadable"   // not read; kept as if its own
)

var popupHistoryNames = map[C.int]string{C.SHIM_POPUP_HISTORY_BLANK: PopupHistoryBlank,
	C.SHIM_POPUP_HISTORY_OWN: PopupHistoryOwn, C.SHIM_POPUP_HISTORY_UNREADABLE: PopupHistoryUnreadable}

// documentSchemes are the schemes Chromium 156 loads as a document in a
// frame, plus Gormlin's own. Any other scheme belongs to another application.
var documentSchemes = map[string]bool{
	"http": true, "https": true, "file": true, "data": true, "about": true,
	"blob": true, "filesystem": true, "javascript": true, "view-source": true,
	"chrome": true, "chrome-extension": true, "chrome-untrusted": true,
	"chrome-search": true, "chrome-error": true, "devtools": true,
	"isolated-app": true, "gormlin": true,
}

// IsAppLink reports whether raw is an address whose scheme the engine does
// not load as a document.
func IsAppLink(raw string) bool {
	scheme, _, found := strings.Cut(raw, ":")
	return found && scheme != "" && !documentSchemes[strings.ToLower(scheme)]
}

// goCefAppLink runs on the CEF UI thread inside on_before_browse, or inside
// on_before_popup for a new tab or window (newWindow), and answers from
// memory. 1 cancels the navigation, or creates no popup; the opener's
// committed page stays. browserID is the opener's for a new window.
//
//export goCefAppLink
func goCefAppLink(owner C.int, browserID C.int, raw *C.ushort, rawLen C.int, userGesture C.int, mainFrame C.int, newWindow C.int, popupHistory C.int,
	epoch C.ulonglong, browser C.ulonglong, profile C.ulonglong, kind C.int) C.int {
	url := decodeUTF16(raw, rawLen)
	if !IsAppLink(url) {
		return 0
	}
	native, live := nativeHosts.Load(uint64(epoch))
	if !live {
		return 1
	}
	h := native.(*Host)
	decision := "navigation_cancelled"
	if newWindow != 0 {
		decision = "new_window_not_created"
	}
	history := popupHistoryNames[popupHistory]
	h.log.Info("browser.app_link.page_kept", "module", moduleBrowser, "receipt", true,
		"handle", int(owner), "browser_id", int(browserID), "url_bytes", len(url),
		"user_gesture", userGesture != 0, "main_frame", mainFrame != 0, "new_window", newWindow != 0,
		"popup_history", history, "decision", decision, "cause", "scheme_is_not_a_document_scheme")
	h.dispatchEvent(Event{Handle: Handle(owner), Kind: EventAppLink,
		AppLink: AppLinkRequest{URL: url, UserGesture: userGesture != 0, MainFrame: mainFrame != 0,
			NewWindow: newWindow != 0, BrowserID: int(browserID), PopupHistory: history,
			Profile: permissionProfile(uint64(epoch), uint64(browser), uint64(profile), int(kind), Handle(owner))}})
	return 1
}
