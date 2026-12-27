//go:build windows && cgo

package capture

/*
#cgo LDFLAGS: -ld3d11 -ldxgi -ldwmapi -lruntimeobject -lole32
#include "wgc.h"
*/
import "C"

import (
	"bytes"
	"image"
	"image/png"
	"time"
	"unsafe"
)

func captureNative(req request) (Result, *Error) {
	started := time.Now().UTC()
	var raw C.wgc_result
	ok := C.wgc_capture(C.uint64_t(req.ChildHWND), C.uint64_t(req.StageHWND), C.uint32_t(req.OwnerPID), &raw)
	defer C.wgc_free(&raw)
	if ok == 0 {
		stage := C.GoString(&raw.stage[0])
		code := "native_failed"
		switch stage {
		case "native_deadline":
			code = "timeout"
		case "capture_unsupported", "capture_support_factory", "frame_pool_factory":
			code = "unsupported"
		case "target_not_visible", "target_cloaked":
			code = "target_not_visible"
		case "target_left_stage":
			code = "target_changed"
		case "geometry_changed", "frame_resized", "frame_origin_unresolved":
			code = "geometry_changed"
		}
		return Result{}, &Error{Code: code, Stage: stage, HRESULT: uint32(raw.hr)}
	}
	w, h := int(raw.width), int(raw.height)
	if w <= 0 || h <= 0 || w > 8192 || h > 8192 || int64(w)*int64(h) > maxPixels || raw.pixels == nil {
		return Result{}, &Error{Code: "native_failed", Stage: "pixel_bounds"}
	}
	pixels := C.GoBytes(unsafe.Pointer(raw.pixels), C.int(w*h*4))
	// WGC provides a BGRA composition surface. Preserve its alpha; opaque CEF
	// pixels stay opaque, and no all-black heuristic substitutes for provenance.
	for i := 0; i < len(pixels); i += 4 {
		pixels[i], pixels[i+2] = pixels[i+2], pixels[i]
	}
	img := &image.RGBA{Pix: pixels, Stride: w * 4, Rect: image.Rect(0, 0, w, h)}
	var buffer bytes.Buffer
	bounded := &limitWriter{writer: &buffer, remaining: maxPNGBytes}
	if err := png.Encode(bounded, img); err != nil {
		return Result{}, &Error{Code: "encode_failed", Stage: "png_encode"}
	}
	driver := "hardware"
	if raw.driver_type == 2 {
		driver = "warp"
	}
	return Result{PNG: buffer.Bytes(), Width: w, Height: h, Metadata: Metadata{
		Source: "windows-graphics-capture", ShellHWND: uint64(raw.shell), ChildHWND: uint64(raw.child), OwnerPID: uint32(raw.owner_pid),
		Before: geometry(raw.before), After: geometry(raw.after), NativeFrameTimestamp100ns: int64(raw.frame_time),
		NativeSessionStart100ns: int64(raw.session_start), TimestampBasis: "QPC expressed in 100ns units; frame not before capture session start",
		D3DDriver: driver, HardwareDeviceHRESULT: uint32(raw.hardware_device_hr),
		StartedAt: started, CompletedAt: time.Now().UTC(), PixelFormat: "SDR BGRA8 UNORM to PNG RGBA",
		ColorLimitation:         "SDR 8-bit capture; HDR fidelity and tone mapping are not provided",
		HostAnnotationsIncluded: true, OSCursorExcluded: raw.cursor_excluded != 0,
		Consistency: "native window frame with stable before/after geometry; no DOM atomicity guarantee",
	}}, nil
}
func bounds(r C.wgc_rect) Bounds {
	return Bounds{X: int(r.left), Y: int(r.top), Width: int(r.right - r.left), Height: int(r.bottom - r.top)}
}
func geometry(g C.wgc_geometry) Geometry {
	kind := "dwm_extended_frame_bounds"
	if g.frame_kind == 2 {
		kind = "physical_window_rect"
	}
	return Geometry{ChildClientScreen: bounds(g.child), FrameScreen: bounds(g.frame), Crop: bounds(g.crop), FrameBoundsKind: kind, DPI: uint32(g.dpi)}
}
