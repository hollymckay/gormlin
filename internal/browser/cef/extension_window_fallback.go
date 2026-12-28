//go:build windows || darwin || linux

package cef

/*
#include "shim_extension_window.h"
*/
import "C"

import (
	"context"
	"errors"
	"fmt"
	"time"
)

var errExtensionWindowMissingTab = errors.New("extension tab open returned no tab ID")

// ExtensionWindowReplacement records the tab created by one native request.
type ExtensionWindowReplacement struct {
	TabID      string
	Unselected bool
	// Rollback reports nil only after the replacement can no longer appear
	// in the strip. Normal fallback needs that proof before showing the source.
	Rollback func(context.Context, error) error
}

func (h *Host) SetPrivateExtensionWindowOutcome(notify func(failed bool)) {
	h.life.extensionOutcome.Store(&notify)
}

func (h *Host) postPrivateExtensionWindowOutcome(failed bool) {
	if notify := h.life.extensionOutcome.Load(); notify != nil && *notify != nil {
		(*notify)(failed)
	}
}

func extensionWindowAdoptedEffect(private, unselected bool) (effect, elapsedKey string) {
	switch {
	case private:
		return "gormlin_private_tab_opened_native_browser_closed", "creation_to_tab_opened_ms"
	case unselected:
		return "gormlin_tab_retained_native_browser_closed", "creation_to_tab_opened_ms"
	default:
		return "gormlin_tab_shown_native_browser_closed", "creation_to_tab_shown_ms"
	}
}

func (h *Host) settleExtensionWindowFallback(key BrowserKey, private bool, replacement ExtensionWindowReplacement, cause string, failure error) (string, error) {
	if !private && replacement.TabID != "" {
		// A close already requested for the source may still settle. Keep the
		// committed replacement and leave the source out of view in that case.
		if cause == "native_close_timeout" {
			return "native_window_restore_withheld", h.abandonExtensionWindow(key)
		}
		if replacement.Rollback == nil {
			return "native_window_restore_withheld", errors.Join(errors.New("replacement close cannot be observed"), h.abandonExtensionWindow(key))
		}
		if failure == nil {
			failure = errors.New(cause)
		}
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		if err := replacement.Rollback(ctx, failure); err != nil {
			return "native_window_restore_withheld", errors.Join(err, h.abandonExtensionWindow(key))
		}
	}
	return h.finishExtensionWindowFallback(key, private)
}

func (h *Host) abandonExtensionWindow(key BrowserKey) error {
	if !key.Valid() || h.BrowserClosed(key) {
		return nil
	}
	return h.extensionWindowDispatch(context.Background(), func() {
		C.shim_extension_window_fallback(C.uint64_t(key.token), 1)
	})
}

func (h *Host) finishExtensionWindowFallback(key BrowserKey, private bool) (string, error) {
	status := C.int(C.SHIM_EXTENSION_WAIT)
	// Keep close admission alive across a busy UI queue. Only the observation
	// of an accepted close has a deadline.
	err := h.extensionWindowDispatch(context.Background(), func() {
		status = C.shim_extension_window_fallback(C.uint64_t(key.token), 0)
	})
	if private {
		if status == C.SHIM_EXTENSION_SOURCE_CLOSED {
			return "native_browser_already_closed", nil
		}
		if err != nil {
			return "native_browser_close_unconfirmed", err
		}
		if status != C.SHIM_EXTENSION_READY {
			return "native_browser_close_unconfirmed", errors.Join(
				fmt.Errorf("native private close refused: status %d", int(status)), h.abandonExtensionWindow(key))
		}
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		tick := time.NewTicker(extensionWindowPoll)
		defer tick.Stop()
		for !h.BrowserClosed(key) {
			select {
			case <-ctx.Done():
				return "native_browser_close_unconfirmed", errors.Join(ctx.Err(), h.abandonExtensionWindow(key))
			case <-tick.C:
			}
		}
		return "native_browser_closed", nil
	}

	switch {
	case status == C.SHIM_EXTENSION_SOURCE_CLOSED:
		return "native_browser_already_closed", nil
	case status == C.SHIM_EXTENSION_UNTOUCHED:
		return "native_window_untouched", nil
	case err != nil:
		return "native_window_visibility_unconfirmed", err
	case status == C.SHIM_EXTENSION_REVEALED_AFTER_HIDE_FAILURE:
		return "native_window_visible_after_hide_failure", nil
	case status != C.SHIM_EXTENSION_READY:
		return "native_window_visibility_unconfirmed", fmt.Errorf("native window visibility restore failed: status %d", int(status))
	default:
		return "native_window_visible", nil
	}
}

func (h *Host) extensionWindowFallback(id int, host, cause, tabID, effect, profile, settleOutcome string, settleMS int64, err, cleanupErr error) {
	var nativeCause error
	var dispatchErr *DispatchError
	if errors.As(err, &dispatchErr) {
		nativeCause = dispatchErr.Cause
	}
	h.log.Warn("browser extension window fallback", "module", moduleBrowser, "receipt", true,
		"source_browser_id", id, "url_host", host, "new_tab_id", tabID, "cause", cause, "effect", effect,
		"profile", profile, "settle_ms", settleMS, "settle_outcome", settleOutcome,
		"error", err, "native_cause", nativeCause, "cleanup_error", cleanupErr)
}
