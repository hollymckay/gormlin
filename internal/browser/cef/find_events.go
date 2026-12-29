//go:build windows || darwin || linux

package cef

/*
#include "shim.h"
#include "shim_find.h"
*/
import "C"

import (
	"context"
	"log/slog"
	"runtime"
)

// EventFindResult reports find-in-page progress (shim_find.c). 21 and 22 are
// the shell context-menu kinds.
const EventFindResult EventKind = 23

// FindInfo is one find result: Search the number Find was given for the search
// it answers, Count matches, ActiveOrdinal the 1-based
// current match (0 when none is selected), Final true on the last update of a
// search. The searched text is never carried.
type FindInfo struct {
	Search        int
	Count         int
	ActiveOrdinal int
	Final         bool
}

//export goCefFindResult
func goCefFindResult(handle C.int, search C.int, count C.int, active C.int, final C.int) {
	if handle <= 0 {
		return
	}
	h := getActiveHost()
	if h == nil {
		slog.Warn("cef.find.no_active_host", "cause", "no_active_host", "effect", "native_event_dropped_after_host_shutdown", "module", moduleBrowser)
		return
	}
	h.dispatchEvent(Event{Handle: Handle(handle), Kind: EventFindResult,
		Find: FindInfo{Search: int(search), Count: int(count),
			ActiveOrdinal: int(active), Final: final != 0}})
}

// Find searches handle's page for text. findNext true goes to a match: the
// first one of a new text, the next or previous one of the same text. false
// only counts and marks the matches. An empty text ends the search and clears
// the current match. Its results carry search.
func (h *Host) Find(ctx context.Context, handle Handle, search int, text string, forward, findNext bool) error {
	return h.DoContext(ctx, func() error {
		u := utf16Units(text)
		fwd, next := C.int(0), C.int(0)
		if forward {
			fwd = 1
		}
		if findNext {
			next = 1
		}
		C.shim_find_start(C.int(handle), C.int(search), u16ptr(u), C.int(len(u)), fwd, next)
		runtime.KeepAlive(u)
		return nil
	})
}

// StopFinding ends the current search. Its current match becomes the page's
// selection, as in Chrome, so the next search goes on from there.
func (h *Host) StopFinding(ctx context.Context, handle Handle) error {
	return h.DoContext(ctx, func() error { C.shim_find_stop(C.int(handle)); return nil })
}

// ReloadIgnoreCacheContext is the Ctrl+Shift+R reload.
func (h *Host) ReloadIgnoreCacheContext(ctx context.Context, handle Handle) error {
	return h.DoContentContext(ctx, func() error {
		if err := checkNativeInput(ctx, handle); err != nil {
			return err
		}
		C.shim_reload_ignore_cache(C.int(handle))
		return nil
	})
}
