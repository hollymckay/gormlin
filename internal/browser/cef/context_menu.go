//go:build windows || darwin || linux

package cef

/*
#include "shim.h"
*/
import "C"

import (
	"log/slog"
	"strconv"
	"strings"
	"sync/atomic"
)

var contextMenuOperationSequence uint64

func nextContextMenuOperationID(kind string) string {
	return "cef-context-menu-" + kind + "-" +
		strconv.FormatUint(atomic.AddUint64(&contextMenuOperationSequence, 1), 10)
}

func contextMenuIDs(value *C.char) []int {
	if value == nil {
		return []int{}
	}
	text := C.GoString(value)
	if text == "" {
		return []int{}
	}
	parts := strings.Split(text, ",")
	ids := make([]int, 0, len(parts))
	for _, part := range parts {
		id, err := strconv.Atoi(part)
		if err == nil {
			ids = append(ids, id)
		}
	}
	return ids
}

//export goCefContextMenu
func goCefContextMenu(handle C.int, contextKind C.int, decision C.int,
	hasImage C.int, hasLink C.int, hasSelection C.int, editable C.int,
	offeredIDs *C.char, keptIDs *C.char, addedIDs *C.char,
	removedIDs *C.char, surfaceToken C.int, surfaceItems C.int,
	surfaceAgeMS C.int, surfaceCause *C.char) {
	h := getActiveHost()
	if h == nil {
		slog.Warn("cef.context_menu.no_active_host", "cause", "no_active_host", "effect", "native_event_dropped_after_host_shutdown", "module", moduleBrowser,
			"handle", int(handle))
		return
	}
	kindName := rawCode("context_kind", int(contextKind))
	switch int(contextKind) {
	case 1:
		kindName = "browser"
	case 2:
		kindName = "shell"
	case 5: // SHIM_CONTEXT_SECURE
		kindName = "secure"
	}
	policy := "chromium_native_items_filtered"
	decisionName := "show"
	cause := "allowed_items_remain"
	if int(decision) == 2 {
		policy = "empty_suppressed"
		decisionName = "suppress"
		cause = "filter_removed_everything"
	}
	if int(contextKind) == 2 && surfaceCause != nil && C.GoString(surfaceCause) != "" {
		cause = C.GoString(surfaceCause)
	}
	h.log.Info("cef.context_menu.policy", "module", moduleBrowser, "receipt", true,
		"operation_id", nextContextMenuOperationID("policy"),
		"handle", int(handle), "context_kind", int(contextKind),
		"context_kind_name", kindName, "policy", policy,
		"decision", decisionName, "cause", cause,
		"surface_token", int(surfaceToken), "surface_items", int(surfaceItems),
		"surface_age_ms", int(surfaceAgeMS),
		"has_image", hasImage != 0, "has_link", hasLink != 0,
		"has_selection", hasSelection != 0, "editable", editable != 0,
		"offered_ids", contextMenuIDs(offeredIDs),
		"kept_ids", contextMenuIDs(keptIDs),
		"added_ids", contextMenuIDs(addedIDs),
		"removed_ids", contextMenuIDs(removedIDs))
	if int(contextKind) == 2 && surfaceCause != nil {
		cause := C.GoString(surfaceCause)
		switch cause {
		case "surface_missing", "surface_stale", "menu_item_add_failed", "menu_model_unavailable":
			h.dispatchEvent(Event{Handle: Handle(handle), Kind: EventShellContextMenuNotice,
				ContextKind: 2, ContextMenuCause: cause})
		}
	}
}

//export goCefContextMenuCommand
func goCefContextMenuCommand(handle C.int, command C.int, contextKind C.int,
	performed C.int, causeCode C.int) {
	h := getActiveHost()
	if h == nil {
		return
	}
	name := "command_" + strconv.Itoa(int(command))
	switch int(command) {
	case 26504:
		name = "gormlin_home"
	case 26505:
		name = "open_link_tab"
	case 26506:
		name = "copy_image"
	case 26507:
		name = "save_image_as"
	case 26508:
		name = "copy_image_address"
	case 26509:
		name = "copy_link_address"
	case 26510:
		name = "search_selection"
	case 35002: // Chrome's IDC_VIEW_SOURCE, opened in a Gormlin tab
		name = "view_page_source"
	case 200, 201, 202, 203, 204, 41000, 41001, 41002, 41003, 41004: // CEF's ids in the shell, Chrome's in pages
		name = "spelling_suggestion"
	case 206, 41110:
		name = "add_to_dictionary"
	}
	decision := "not_performed"
	if performed != 0 {
		decision = "performed"
	}
	cause := "action_completed"
	switch int(causeCode) {
	case 1:
		cause = "home_navigation_unavailable"
	case 2:
		cause = "link_url_unavailable"
	case 3:
		cause = "home_navigation_dispatched"
	case 4:
		cause = "host_event_queued"
	case 5:
		cause = "page_address_or_selection_unavailable"
	case 6:
		decision, cause = "delegated", "handed_to_chromium" // Chromium acts after this line
	case 7:
		decision, cause = "refused", "tab_keeps_nothing"
	}
	h.log.Info("cef.context_menu.command", "module", moduleBrowser, "receipt", true,
		"operation_id", nextContextMenuOperationID("command"),
		"handle", int(handle), "context_kind", int(contextKind),
		"command", name, "decision", decision,
		"cause", cause, "performed", performed != 0)
}
