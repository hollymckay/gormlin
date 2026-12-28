//go:build windows || darwin || linux

package cef

/*
#include "shim.h"
*/
import "C"

import "log/slog"

// Receipts from shim_popup_tab_{windows.c,darwin.m,linux.c}: a page's popup
// that CEF creates at the stage and the shim adopts as a Gormlin tab.

var (
	tabMatches = map[int]string{1: "root_shell", 2: "opener_pending_order", 3: "no_pending_request", 4: "exact_lifecycle_popup_no_widget"}
	tabCauses  = map[int]string{1: "shell_window_unavailable", 2: "pending_table_full",
		3: "webmcp_page_script_unavailable", 4: "tab_slot_allocation_failed", 5: "creation_aborted",
		6: "tab_slot_unavailable", 7: "opener_closed_before_creation", 8: "popup_adoption_failed"}
)

//export goCefPopupTabAdopted
func goCefPopupTabAdopted(handle, openerHandle, browserID, popupID, disposition, matchedBy C.int, url *C.ushort, urlLen C.int, privateElapsedMS C.longlong) {
	h := getActiveHost()
	if h == nil {
		slog.Warn("cef.popup.tab.no_active_host", "cause", "no_active_host", "effect", "native_event_dropped_after_host_shutdown", "module", moduleBrowser, "handle", int(handle))
		return
	}
	how := tabMatches[int(matchedBy)]
	args := []any{"module", moduleBrowser, "receipt", true, "handle", int(handle),
		"opener_handle", int(openerHandle), "popup_browser_id", int(browserID), "popup_id", int(popupID),
		"route", "tab_adopted", "disposition", DispositionName(int(disposition)), "matched_by", how}
	if matchedBy == 3 {
		h.log.Warn("cef.popup.tab_adopted", append(args, "cause", "shell_child_without_tab_request")...)
	} else {
		h.log.Info("cef.popup.tab_adopted", args...)
	}
	key, _ := h.BrowserKey(Handle(handle))
	openerKey, _ := h.BrowserKey(Handle(openerHandle))
	var context BrowserContext
	var generation SecureGeneration
	actual, err := h.contextReadbackOnHost(Handle(handle)) // already on CEF UI
	if err == nil && key.Valid() && actual.SameExpected && !actual.SharesOtherStorage && h.contextPathMatches(actual) {
		if actual.Context == ContentContext || actual.Context == PrivateContext {
			context = actual.Context
		} else if actual.Context == SecureContext {
			generation = SecureGeneration{epoch: key.epoch, token: uint64(C.shim_profile_for_browser(C.uint64_t(key.token)))}
			if generation.Valid() {
				context = SecureContext
			}
		}
	}
	// Unknown isolation is deliberately not projected as an ordinary tab. Its
	// exact key still lets the retained application owner close/reconcile it.
	h.dispatchEvent(Event{Handle: Handle(handle), Key: key, Kind: EventPopupTabAdopted, Popup: PopupInfo{
		BrowserID: int64(browserID), PopupID: int64(popupID), Disposition: int(disposition),
		AsTab: true, OpenerHandle: Handle(openerHandle), MatchedBy: how, Context: context, Generation: generation, URL: decodeUTF16(url, urlLen),
		PrivateOpener: privateElapsedMS >= 0, OpenerKey: openerKey, ElapsedMS: int64(privateElapsedMS)}})
}

//export goCefPopupTabFailed
func goCefPopupTabFailed(handle, openerHandle, popupID, cause C.int, detail *C.char) {
	h := getActiveHost()
	if h == nil {
		slog.Warn("cef.popup.tab.no_active_host", "cause", "no_active_host", "effect", "native_event_dropped_after_host_shutdown", "module", moduleBrowser, "opener_handle", int(openerHandle))
		return
	}
	args := []any{"module", moduleBrowser, "receipt", true, "handle", int(handle),
		"opener_handle", int(openerHandle), "popup_id", int(popupID), "route", "tab_adopted",
		"cause", tabCauses[int(cause)]}
	if d := C.GoString(detail); d != "" {
		args = append(args, "detail", d)
	}
	switch cause {
	case 5, 7:
		h.log.Info("cef.popup.tab_released", append(args, "effect", "reserved_tab_slot_freed")...)
	case 6, 8:
		h.log.Error("cef.popup.tab_adoption_failed", append(args, "effect", "native_popup_retained_by_lifecycle_owner")...)
	default:
		h.log.Warn("cef.popup.tab_refused", append(args, "effect", "popup_not_created")...)
	}
}
