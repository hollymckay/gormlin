//go:build windows || darwin || linux

package cef

/*
#include "shim.h"
*/
import "C"

// EventDownloadPopup is a tab or popup window that never showed a page of its
// own and whose download has its file now, or was refused one: nothing
// is left for it to show. Handle is its own tab, or the opener's tab for a
// popup window. Go-only: never a SHIM_EV code.
const EventDownloadPopup EventKind = 74

// goCefDownloadPopup runs on the CEF UI thread, once for each such popup
// (shim_download_keep.c).
//
//export goCefDownloadPopup
func goCefDownloadPopup(owner, browserID C.int, epoch, browser, profile C.ulonglong, kind C.int) {
	native, live := nativeHosts.Load(uint64(epoch))
	if !live {
		return // the host has shut down, and its browsers with it
	}
	native.(*Host).dispatchEvent(Event{Handle: Handle(owner), Kind: EventDownloadPopup,
		DownloadPopup: PagePopup{BrowserID: int(browserID), History: PopupHistoryBlank,
			Browser: permissionProfile(uint64(epoch), uint64(browser), uint64(profile), int(kind), Handle(owner)).Browser}})
}

// goCefDownloadAgain is the receipt of a download whose page closed itself
// while it ran, which cuts it off: it is asked for again from browserID, and 0
// says that it cannot be (shim_download.c).
//
//export goCefDownloadAgain
func goCefDownloadAgain(handle C.int, id C.uint, browserID C.int) {
	if h := getActiveHost(); h != nil {
		h.log.Info("cef.download.its_page_closed", "module", moduleBrowser, "receipt", true, "handle", int(handle),
			"download_id", uint32(id), "asked_again", browserID != 0, "from_browser_id", int(browserID))
	}
}

// goCefBrowserKept is the receipt of a browser that stays, unseen, after its
// tab or window closed, because CEF reports a download only while the browser
// it came from lives (shim_download_keep.c).
//
//export goCefBrowserKept
func goCefBrowserKept(handle, browserID, event C.int) {
	h := getActiveHost()
	if h == nil {
		return // shutting down: every browser is closed for good
	}
	args := []any{"module", moduleBrowser, "receipt", true, "handle", int(handle), "browser_id", int(browserID)}
	switch event {
	case 1:
		h.log.Info("cef.close.page_left_for_download", append(args, "next", "about_blank_then_off_the_screen")...)
	case 2:
		h.log.Info("cef.close.browser_kept_for_download", append(args, "effect", "off_the_screen_until_the_last_download_update")...)
	case 3:
		h.log.Info("cef.close.kept_browser_closing", append(args, "cause", "last_download_update")...)
	case 4:
		h.log.Error("cef.close.browser_kept_for_download", append(args, "cause", "native_window_not_hidden",
			"effect", "an_empty_window_stays_until_the_last_download_update")...)
	case 5:
		h.log.Error("cef.close.kept_browser_not_closed", append(args, "cause", "native_close_not_started",
			"effect", "an_unseen_browser_stays_until_gormlin_quits")...)
	}
}
