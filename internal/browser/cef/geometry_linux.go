//go:build linux

package cef

/*
#include "shim.h"
*/
import "C"

import (
	"context"
	"errors"
)

// Linux readback reports the actual X11 child XID, shell parent, sibling,
// physical-pixel bounds, shape, and cursor geometry. X11 does not expose
// the platform-specific native hit-test chain reported by Windows.
type WindowReadback struct {
	HWND, Parent, Prev, Next uintptr
	NativeChild, Cursor      uintptr
	GeometryRevision         uint64
	Hit0, Hit1, Hit2, Hit3   uintptr
	X, Y, Width, Height      int
	RegionType               int
	Visible                  bool
}
type OcclusionRect struct{ X, Y, Width, Height, Radius int }

func (h *Host) WindowReadback(handle Handle) (WindowReadback, error) {
	return h.WindowReadbackContext(context.Background(), handle)
}

func (h *Host) WindowReadbackContext(ctx context.Context, handle Handle) (WindowReadback, error) {
	var raw C.shim_window_readback_t
	if err := h.DoContext(ctx, func() error {
		if C.shim_window_readback(C.int(handle), &raw) == 0 {
			return errors.New("cef: Linux X11 content-window readback unavailable")
		}
		return nil
	}); err != nil {
		return WindowReadback{}, err
	}
	return WindowReadback{HWND: uintptr(raw.hwnd), Parent: uintptr(raw.parent),
		NativeChild: uintptr(raw.native_child),
		Cursor:      uintptr(raw.cursor), GeometryRevision: uint64(raw.geometry_revision),
		X: int(raw.x), Y: int(raw.y), Width: int(raw.width), Height: int(raw.height),
		RegionType: int(raw.region_type), Visible: raw.visible != 0}, nil
}

func (h *Host) SetWindowOcclusions(handle Handle, rects []OcclusionRect) error {
	raw := make([]C.shim_occlusion_rect_t, len(rects))
	for i, rect := range rects {
		raw[i].x, raw[i].y = C.int(rect.X), C.int(rect.Y)
		raw[i].width, raw[i].height, raw[i].radius = C.int(rect.Width), C.int(rect.Height), C.int(rect.Radius)
	}
	return h.DoContent(func() error {
		var ptr *C.shim_occlusion_rect_t
		if len(raw) > 0 {
			ptr = &raw[0]
		}
		if C.shim_set_window_occlusions(C.int(handle), ptr, C.int(len(raw))) == 0 {
			return errors.New("cef: Linux X11 content-window occlusion update failed")
		}
		return nil
	})
}
