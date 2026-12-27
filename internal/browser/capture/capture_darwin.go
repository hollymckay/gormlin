//go:build darwin && cgo

package capture

/*
#cgo LDFLAGS: -framework AppKit -framework CoreGraphics -framework CoreMedia -framework CoreVideo -framework ImageIO -framework ScreenCaptureKit
#include <stdlib.h>
#include "mac_capture.h"
*/
import "C"

import (
	"bytes"
	"context"
	"fmt"
	"image/png"
	"io"
	"log/slog"
	"math"
	"os"
	"time"
	"unsafe"
)

func Capture(context.Context, uintptr, uint32) (Result, error) {
	return Result{}, &Error{Code: "main_dispatch_required", Stage: "appkit_view_lookup"}
}

func WorkerMain(args []string, stdin io.Reader, stdout, stderr io.Writer) (bool, int) {
	if len(args) == 0 || args[0] != workerArg {
		return false, 0
	}
	return true, 2 // NSView pointers cannot be sent to another process.
}

func snapshot(ctx context.Context, view uintptr, pid uint32, dispatch MainDispatch) (C.mac_snapshot_t, error) {
	reply := make(chan C.mac_snapshot_t, 1)
	err := dispatch(ctx, func() error {
		reply <- C.mac_snapshot(C.uintptr_t(view), C.uint32_t(pid))
		return nil
	})
	if err != nil {
		return C.mac_snapshot_t{}, fmt.Errorf("browser capture: AppKit view dispatch: %w", err)
	}
	observed := <-reply
	if observed.error != nil {
		return C.mac_snapshot_t{}, &Error{Code: "target_unavailable", Stage: C.GoString(observed.error)}
	}
	return observed, nil
}

// cover_h is left to crop_view, which checks it against the picture: in full screen a capture itself can change it.
func sameSnapshot(a, b C.mac_snapshot_t) bool {
	return a.window_id == b.window_id && a.frame_x == b.frame_x && a.frame_y == b.frame_y &&
		a.server_x == b.server_x && a.server_y == b.server_y &&
		a.server_w == b.server_w && a.server_h == b.server_h &&
		a.frame_w == b.frame_w && a.frame_h == b.frame_h && a.view_x == b.view_x &&
		a.view_y == b.view_y && a.view_w == b.view_w && a.view_h == b.view_h &&
		a.backing_scale == b.backing_scale && a.is_child == b.is_child &&
		a.cover_x == b.cover_x && a.cover_y == b.cover_y && a.cover_w == b.cover_w
}

// CaptureWithDispatcher observes CEF's NSView on its AppKit thread, captures
// its exact ScreenCaptureKit window off that thread, then verifies identity and
// geometry. It returns only when the native capture has stopped.
func CaptureWithDispatcher(ctx context.Context, view uintptr, pid uint32, dispatch MainDispatch) (Result, error) {
	if view == 0 || pid == 0 || pid != uint32(os.Getpid()) || dispatch == nil {
		return Result{}, &Error{Code: "invalid_target", Stage: "parent_identity"}
	}
	started := time.Now()
	before, err := snapshot(ctx, view, pid, dispatch)
	if err != nil {
		return Result{}, err
	}
	if ctx.Err() != nil {
		return Result{}, contextError(ctx, "before_capture")
	}
	image := C.mac_capture_screenshotkit_window(before, 5500)
	defer C.free(unsafe.Pointer(image.png))
	if image.error != nil {
		stage := C.GoString(image.error)
		if detail := C.GoString(&image.detail[0]); detail != "" {
			stage += " " + detail
		}
		return Result{}, &Error{Code: "capture_failed", Stage: stage}
	}
	if image.png_len == 0 || image.png_len > C.size_t(maxPNGBytes) {
		return Result{}, &Error{Code: "capture_failed", Stage: "png_size"}
	}
	pixels := C.GoBytes(unsafe.Pointer(image.png), C.int(image.png_len))
	if ctx.Err() != nil {
		return Result{}, contextError(ctx, "after_capture")
	}
	after, err := snapshot(ctx, view, pid, dispatch)
	if err != nil {
		return Result{}, err
	}
	if !sameSnapshot(before, after) {
		return Result{}, &Error{Code: "target_changed", Stage: "geometry_recheck"}
	}
	width, height := int(image.width), int(image.height)
	if width <= 0 || height <= 0 || int64(width)*int64(height) > maxPixels {
		return Result{}, &Error{Code: "capture_failed", Stage: "crop_size"}
	}
	decoded, err := png.DecodeConfig(bytes.NewReader(pixels))
	if err != nil || decoded.Width != width || decoded.Height != height {
		return Result{}, &Error{Code: "capture_failed", Stage: "png_dimensions"}
	}
	frameX := int(math.Round(float64(before.server_x) * float64(image.frame_width) / float64(before.server_w)))
	frameY := int(math.Round(float64(before.server_y) * float64(image.frame_height) / float64(before.server_h)))
	geometry := Geometry{
		FrameScreen:       Bounds{X: frameX, Y: frameY, Width: int(image.frame_width), Height: int(image.frame_height)},
		ChildClientScreen: Bounds{X: frameX + int(image.crop_x), Y: frameY + int(image.crop_y), Width: width, Height: height},
		Crop:              Bounds{X: int(image.crop_x), Y: int(image.crop_y), Width: width, Height: height},
		FrameBoundsKind:   "windowserver_points_scaled_to_capture_pixels",
	}
	result := Result{PNG: pixels, Width: width, Height: height, Metadata: Metadata{
		Source: "macos-screencapturekit-single-window", OwnerPID: pid,
		MacWindowID: uint32(before.window_id), MacViewHandle: uint64(view),
		BackingScale: float64(before.backing_scale), Before: geometry, After: geometry,
		TimestampBasis: "host_wall_clock_capture_interval", StartedAt: started,
		CompletedAt: time.Now(), PixelFormat: "png",
		ColorLimitation:         "CoreGraphics PNG encoding may convert source color profile and dynamic range",
		HostAnnotationsIncluded: true,
		Consistency:             "same_view_window_and_geometry_before_after_capture",
	}}
	slog.InfoContext(ctx, "browser capture completed", "module", "browser", "source", result.Metadata.Source,
		"window_id", result.Metadata.MacWindowID, "owner_pid", pid, "width", width, "height", height,
		"elapsed_ms", result.Metadata.CompletedAt.Sub(started).Milliseconds())
	return result, nil
}
