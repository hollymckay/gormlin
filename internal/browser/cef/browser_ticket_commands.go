//go:build windows || darwin || linux

package cef

/*
#include "shim.h"
#include "shim_presentation_api.h"
static int show_owned_browser(int handle,int visible) {
#if defined(__APPLE__)
 if(shim_mac_content_is_handle(handle))return shim_mac_content_show(handle,visible);
 return shim_views_show(handle,visible);
#elif defined(__linux__)
 return shim_views_show(handle,visible);
#else
 shim_show(handle,visible);return 1;
#endif
}
*/
import "C"
import (
	"context"
	"errors"
	"runtime"
)

// NavigationNotStartedError is the native main-frame refusal, not a waiter
// timeout. No navigation was accepted; a later explicit attempt may retry.
type NavigationNotStartedError struct{}

func (*NavigationNotStartedError) Error() string {
	return "cef: navigation refused: main frame unavailable"
}

// The guard executes on the UI thread immediately before the effect. A raw
// handle is never sufficient authority after native retirement/replacement.
func (h *Host) browserGuard(key BrowserKey, guards ...func() error) func() error {
	return func() error {
		if !key.Valid() || key.epoch != h.life.epoch || uint64(C.shim_lifecycle_browser_key(C.int(key.handle))) != key.token {
			return ErrCloseTargetGone
		}
		if err := h.refuseNativeCloseContent(key.handle); err != nil {
			return err
		}
		for _, guard := range guards {
			if guard != nil {
				if err := guard(); err != nil {
					return err
				}
			}
		}
		return nil
	}
}

// StopBrowserLoad is a toolbar cancellation of the selected page load. The
// native lifetime guard still qualifies the browser key at execution.
func (h *Host) StopBrowserLoad(ctx context.Context, key BrowserKey) error {
	_, err := h.Dispatch(ctx, dispatchBrowserStop, h.browserGuard(key), func() error {
		C.shim_stop_load(C.int(key.handle))
		return nil
	}).Wait(ctx)
	return err
}

func (h *Host) ShowBrowser(ctx context.Context, key BrowserKey, visible bool, guards ...func() error) *DispatchTicket {
	return h.showBrowser(ctx, key, visible, false, guards...)
}

// HideBrowserPane records the shell's hide intent even when a separate
// bounds apply is waiting for a fresh shell measurement.
func (h *Host) HideBrowserPane(ctx context.Context, key BrowserKey, guards ...func() error) *DispatchTicket {
	return h.showBrowser(ctx, key, false, true, guards...)
}

func (h *Host) showBrowser(ctx context.Context, key BrowserKey, visible, paneHidden bool, guards ...func() error) *DispatchTicket {
	admission, guard := h.presentationDispatch(ctx, key, guards...)
	return h.Dispatch(ctx, admission, guard, func() error {
		if paneHidden {
			h.noteBrowserPaneHidden(key.handle)
		}
		show := 0
		if visible {
			show = 1
		}
		if C.show_owned_browser(C.int(key.handle), C.int(show)) == 0 {
			return errors.New("cef: native browser visibility unavailable")
		}
		return nil
	})
}
func (h *Host) NavigateBrowser(ctx context.Context, key BrowserKey, url string, guards ...func() error) *DispatchTicket {
	return h.navigate(ctx, key, url, nil, guards...)
}

// NavigateLink loads a link with the referrer of the page it was clicked on
// (Event.LinkReferrer).
func (h *Host) NavigateLink(ctx context.Context, key BrowserKey, url string, referrer int, guards ...func() error) *DispatchTicket {
	return h.navigate(ctx, key, url, &referrer, guards...)
}

func (h *Host) navigate(ctx context.Context, key BrowserKey, url string, link *int, guards ...func() error) *DispatchTicket {
	return h.Dispatch(ctx, DispatchContent, func() error {
		if err := h.browserGuard(key, guards...)(); err != nil {
			return err
		}
		return checkNativeInput(ctx, key.handle)
	}, func() error {
		u := utf16Units(url)
		var accepted C.int
		if link != nil {
			accepted = C.shim_load_link(C.int(key.handle), u16ptr(u), C.int(len(u)), C.int(*link))
		} else {
			accepted = C.shim_load_url(C.int(key.handle), u16ptr(u), C.int(len(u)))
		}
		runtime.KeepAlive(u)
		if accepted == 0 {
			return &NavigationNotStartedError{}
		}
		return nil
	})
}
func (h *Host) FocusBrowser(ctx context.Context, key BrowserKey) *DispatchTicket {
	return h.Dispatch(ctx, DispatchContent, h.browserGuard(key, func() error { return checkNativeInput(ctx, key.handle) }), func() error {
		C.shim_focus(C.int(key.handle))
		return nil
	})
}
