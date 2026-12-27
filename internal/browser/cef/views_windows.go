//go:build windows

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
	"time"
	"unsafe"

	"github.com/jeffpierce/gormlin/tools/icons"
)

// WindowState is read from the live CEF Views top-level window.
type WindowState struct {
	Present   bool
	Visible   bool
	Minimized bool
	Maximized bool
	Closed    bool
}

var ErrWindowActionUnavailable = errors.New("cef: window action unavailable")

// CreateShellWindow creates the CEF-owned top-level application window and
// shell BrowserView on the shell request context. Pass about:blank, bind the
// privileged channel, then navigate to the local shell origin. centerDefault
// centers only an unsaved launch; restored coordinates are fitted, not recentered.
func (h *Host) CreateShellWindow(url string, size Rect, centerDefault bool) (Handle, error) {
	if size.W <= 0 || size.H <= 0 {
		return 0, fmt.Errorf("cef: invalid shell window size %dx%d", size.W, size.H)
	}
	var handle Handle
	err := h.Do(func() error {
		if h.views {
			return errors.New("cef: shell window already created")
		}
		center := C.int(0)
		if centerDefault {
			center = 1
		}
		title := utf16Units(h.opts.Title)
		u := utf16Units(url)
		handle = Handle(C.shim_create_shell_window(C.int(size.X), C.int(size.Y), C.int(size.W), C.int(size.H), center,
			u16ptr(title), C.int(len(title)), u16ptr(u), C.int(len(u)),
			(*C.uchar)(unsafe.Pointer(&icons.ICO[0])), C.int(len(icons.ICO))))
		runtime.KeepAlive(title)
		runtime.KeepAlive(u)
		runtime.KeepAlive(icons.ICO)
		if handle == 0 {
			return fmt.Errorf("cef: CEF Views shell window creation failed: cause=%s",
				C.GoString(C.shim_creation_error()))
		}
		h.views = true
		h.log.Info("cef.views.shell_window.created", "module", moduleBrowser,
			"receipt", true, "handle", handle, "width_dip", size.W,
			"height_dip", size.H)
		return nil
	})
	if err != nil {
		return 0, err
	}
	if err := h.waitViewsBrowser(handle, ShellContext); err != nil {
		return 0, err
	}
	return handle, nil
}

// BrowserView creation is asynchronous after attachment. Poll the actual CEF
// browser slot while the owner thread pumps; a timeout is an explicit failure.
func (h *Host) waitViewsBrowser(handle Handle, expected BrowserContext) error {
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		var ready bool
		err := h.Do(func() error {
			ready = C.shim_views_ready(C.int(handle)) != 0
			return nil
		})
		if err != nil {
			return err
		}
		if ready {
			actual, err := h.ReadContext(handle)
			if err != nil || actual.Context != expected || !actual.SameExpected ||
				actual.SharesOtherStorage || !h.contextPathMatches(actual) {
				return fmt.Errorf("cef: Views context isolation failed: handle=%d expected=%s actual=%+v read_error=%v",
					handle, expected, actual, err)
			}
			h.log.Info("cef.views.browser.ready", "module", moduleBrowser,
				"receipt", true, "handle", handle, "context", actual.Context,
				"actual_cache_path", actual.CachePath)
			return nil
		}
		time.Sleep(10 * time.Millisecond)
	}
	return fmt.Errorf("cef: Views browser creation timed out: handle=%d context=%s",
		handle, expected)
}

// WindowAction applies a direct CEF Views window verb.
func (h *Host) WindowAction(action string) error {
	codes := map[string]C.int{"minimize": 1, "maximize": 2, "restore": 3}
	code, ok := codes[action]
	if !ok {
		return fmt.Errorf("%w: %s", ErrWindowActionUnavailable, action)
	}
	return h.Do(func() error {
		if C.shim_views_window_action(code) == 0 {
			return fmt.Errorf("%w: %s", ErrWindowActionUnavailable, action)
		}
		h.log.Info("cef.views.window.action", "module", moduleBrowser,
			"receipt", true, "action", action)
		return nil
	})
}

func (h *Host) WindowState() (WindowState, error) {
	var state WindowState
	err := h.doDuringShutdown(context.Background(), func() error {
		bits := int(C.shim_views_window_state())
		state = WindowState{Present: bits&1 != 0, Visible: bits&2 != 0,
			Minimized: bits&4 != 0, Maximized: bits&8 != 0, Closed: bits&16 != 0}
		return nil
	})
	return state, err
}

func (h *Host) CurrentWindowBounds() (WindowBounds, error) {
	var out WindowBounds
	err := h.Do(func() error {
		var x, y, width, height C.int
		if C.shim_views_window_bounds(&x, &y, &width, &height) == 0 {
			return ErrWindowActionUnavailable
		}
		state := int(C.shim_views_window_state())
		out = WindowBounds{X: int32(x), Y: int32(y), W: int32(width), H: int32(height),
			Maximized: state&8 != 0, Minimized: state&4 != 0}
		return nil
	})
	return out, err
}

func (h *Host) NativeWindowHandle() (uintptr, error) {
	var out uintptr
	err := h.Do(func() error {
		out = uintptr(C.shim_views_window_handle())
		if out == 0 {
			return ErrWindowActionUnavailable
		}
		return nil
	})
	return out, err
}
