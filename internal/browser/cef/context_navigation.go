//go:build windows || darwin || linux

package cef

/*
#include "shim.h"
*/
import "C"

import (
	"context"
	"errors"
	"fmt"
	"runtime"
)

// Context variants use the same native calls as the legacy methods, with
// cancellation enforced at the host queue's execution boundary.
func (h *Host) NavigateContext(ctx context.Context, handle Handle, url string) error {
	return h.DoHandleMutationContext(ctx, handle, func() error {
		if err := checkNativeInput(ctx, handle); err != nil {
			return err
		}
		u := utf16Units(url)
		accepted := C.shim_load_url(C.int(handle), u16ptr(u), C.int(len(u)))
		runtime.KeepAlive(u)
		if accepted == 0 {
			// shim_load_url returns 0 before it ever calls load_url (no browser,
			// no URL, no main frame), so nothing was dispatched: this is a proven
			// refusal, not an interrupted effect. Type it with the same code the
			// exact browser navigation reports (NavigationNotStartedError carries
			// the same cause) so downstream receipts keep a saved page instead of
			// retiring it for a load that never began.
			return &DispatchError{Code: "native_dispatch_rejected", EffectStarted: false,
				Cause: fmt.Errorf("cef: navigation refused: handle=%d main frame unavailable", handle)}
		}
		return nil
	})
}

func (h *Host) EvalContext(ctx context.Context, handle Handle, js string) error {
	return h.DoHandleMutationContext(ctx, handle, func() error {
		u := utf16Units(js)
		C.shim_eval_js(C.int(handle), u16ptr(u), C.int(len(u)))
		return nil
	})
}

func (h *Host) BackContext(ctx context.Context, handle Handle) error {
	return h.DoContentContext(ctx, func() error {
		if err := checkNativeInput(ctx, handle); err != nil {
			return err
		}
		if C.shim_go_back(C.int(handle)) == 0 {
			return &DispatchError{Code: "no_history", EffectStarted: false, Cause: errors.New("cef: no back history")}
		}
		return nil
	})
}

func (h *Host) ForwardContext(ctx context.Context, handle Handle) error {
	return h.DoContentContext(ctx, func() error {
		if err := checkNativeInput(ctx, handle); err != nil {
			return err
		}
		if C.shim_go_forward(C.int(handle)) == 0 {
			return &DispatchError{Code: "no_history", EffectStarted: false, Cause: errors.New("cef: no forward history")}
		}
		return nil
	})
}

func (h *Host) ReloadContext(ctx context.Context, handle Handle) error {
	return h.DoContentContext(ctx, func() error {
		if err := checkNativeInput(ctx, handle); err != nil {
			return err
		}
		C.shim_reload(C.int(handle))
		return nil
	})
}

func (h *Host) StopLoadContext(ctx context.Context, handle Handle) error {
	return h.DoContentContext(ctx, func() error {
		if err := checkNativeInput(ctx, handle); err != nil {
			return err
		}
		C.shim_stop_load(C.int(handle))
		return nil
	})
}

func (h *Host) FocusContext(ctx context.Context, handle Handle) error {
	return h.DoHandleMutationContext(ctx, handle, func() error {
		if err := checkNativeInput(ctx, handle); err != nil {
			return err
		}
		C.shim_focus(C.int(handle))
		return nil
	})
}

// A buffered result avoids reading a captured variable if cancellation returns
// while the native callback is still running.
func (h *Host) WindowHandleContext(ctx context.Context, handle Handle) (uintptr, error) {
	result := make(chan uintptr, 1)
	err := h.DoContext(ctx, func() error {
		result <- uintptr(C.shim_get_hwnd(C.int(handle)))
		return nil
	})
	if err != nil {
		return 0, err
	}
	return <-result, nil
}
