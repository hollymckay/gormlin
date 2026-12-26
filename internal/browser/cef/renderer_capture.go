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
	"os"
	"runtime"
	"time"

	"github.com/jeffpierce/gormlin/internal/browser/capture"
)

// CaptureRenderer captures the exact live CEF surface through the native
// platform capture backend. A page that is not on screen is captured where
// nobody sees it (renderer_capture_hidden.go); what the person sees, the active
// tab and the focus stay as they are. allowed, when set, is asked again before
// the page is touched: a capture may have waited its turn. It must not block.
func (h *Host) CaptureRenderer(ctx context.Context, handle Handle, allowed func() error) (capture.Result, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if allowed == nil {
		allowed = func() error { return nil }
	}
	ctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	result, again, err := h.captureRenderer(ctx, handle, allowed)
	if !again {
		return result, err
	}
	h.log.Info("cef.capture.again", "module", moduleBrowser, "receipt", true, "handle", handle, "effect", "taken_once_more", "cause", err)
	if result, _, err = h.captureRenderer(ctx, handle, allowed); err != nil {
		return result, fmt.Errorf("taking the picture was interrupted; take the screenshot again (%w)", err)
	}
	return result, nil
}

// again says that this picture is worth one more try: the page was shown, hidden,
// moved or taken back during its capture, or the capture process died.
func (h *Host) captureRenderer(ctx context.Context, handle Handle, allowed func() error) (_ capture.Result, again bool, _ error) {
	started := time.Now().UTC()
	if err := allowed(); err != nil {
		return capture.Result{}, false, err
	}
	before, err := h.rendererCaptureTarget(ctx, handle)
	if err != nil {
		return capture.Result{}, false, h.captureTargetRefused(handle, "cef_target_before", err)
	}
	result, hidden, again, err := h.captureHidden(ctx, handle, before.view, allowed)
	if !hidden && err == nil {
		result, err = capture.CaptureWithDispatcher(ctx, uintptr(before.view), uint32(os.Getpid()), h.DoContext)
		if err != nil { // the shell may have hidden the page meanwhile
			again = h.nowHidden(ctx, handle)
		}
	}
	if err != nil {
		cause := err.Error()
		var typed *capture.Error
		if !errors.As(err, &typed) {
			code := "native_failed"
			if errors.Is(err, context.DeadlineExceeded) {
				code = "timeout"
			} else if errors.Is(err, context.Canceled) {
				code = "cancelled"
			}
			err = &capture.Error{Code: code, Stage: "platform_capture", ProcessError: cause}
		}
		h.log.Warn("cef.capture.refused", "module", moduleBrowser, "receipt", true,
			"handle", handle, "browser_id", before.browserID, "source", "platform_capture",
			"stage", captureErrorStage(err), "cause", cause,
			"worker_process_error", captureWorkerProcessError(err),
			"worker_stderr_tail", captureWorkerStderrTail(err))
		return capture.Result{}, again, err
	}
	after, err := h.rendererCaptureTarget(ctx, handle)
	if err != nil {
		return capture.Result{}, false, h.captureTargetRefused(handle, "cef_target_after", err)
	}
	if after != before {
		err := &capture.Error{Code: "target_changed", Stage: "cef_target_validation"}
		h.log.Warn("cef.capture.refused", "module", moduleBrowser, "receipt", true, "handle", handle,
			"browser_id", before.browserID, "source", "platform_capture", "stage", err.Stage,
			"cause", "native browser lifetime or geometry changed during capture")
		// Hiding or showing a page moves it; that is no reason to refuse it.
		return capture.Result{}, hidden || h.nowHidden(ctx, handle), err
	}
	result.Metadata.BrowserID = int64(before.browserID)
	result.Metadata.RendererViewHandle = before.view
	result.Metadata.RendererTargetBounds = &before.bounds
	result.Metadata.RendererTargetBoundsUnit = captureBoundsUnit()
	result.Metadata.StartedAt = started
	result.Metadata.CompletedAt = time.Now().UTC()
	result.Metadata.Consistency = "same_native_browser_lifetime_and_geometry_before_after; DOM_and_pixels_not_atomic"
	h.log.Info("cef.capture.observed", "module", moduleBrowser, "receipt", true,
		"handle", handle, "browser_id", before.browserID,
		"view", before.view, "native_child", before.nativeChild, "geometry_revision", before.geometryRevision,
		"target_bounds", before.bounds, "source", result.Metadata.Source, "width", result.Width,
		"height", result.Height, "png_bytes", len(result.PNG), "elapsed_ms", time.Since(started).Milliseconds())
	return result, false, nil
}

func captureWorkerProcessError(err error) string {
	var typed *capture.Error
	if errors.As(err, &typed) {
		return typed.ProcessError
	}
	return ""
}

func captureWorkerStderrTail(err error) string {
	var typed *capture.Error
	if errors.As(err, &typed) {
		return typed.WorkerStderrTail
	}
	return ""
}

func (h *Host) captureTargetRefused(handle Handle, stage string, cause error) error {
	code := "invalid_target"
	if errors.Is(cause, context.DeadlineExceeded) {
		code = "timeout"
	} else if errors.Is(cause, context.Canceled) {
		code = "cancelled"
	}
	err := &capture.Error{Code: code, Stage: stage, ProcessError: cause.Error()}
	h.log.Warn("cef.capture.refused", "module", moduleBrowser, "receipt", true,
		"handle", handle, "source", "platform_capture", "stage", stage, "cause", cause.Error())
	return err
}

type rendererCaptureTarget struct {
	browserID        int
	view             uint64
	nativeChild      uint64
	geometryRevision uint64
	bounds           capture.Bounds
}

func (h *Host) rendererCaptureTarget(ctx context.Context, handle Handle) (rendererCaptureTarget, error) {
	var target rendererCaptureTarget
	err := h.DoContext(ctx, func() error {
		var native C.shim_capture_target_t
		if C.shim_capture_target(C.int(handle), &native) == 0 {
			return fmt.Errorf("native browser target unavailable")
		}
		target = rendererCaptureTarget{browserID: int(native.browser_id), view: uint64(native.view),
			nativeChild: uint64(native.native_child), geometryRevision: uint64(native.geometry_revision),
			bounds: capture.Bounds{X: int(native.x), Y: int(native.y), Width: int(native.width), Height: int(native.height)}}
		return nil
	})
	return target, err
}

func captureErrorStage(err error) string {
	var typed *capture.Error
	if errors.As(err, &typed) {
		return typed.Stage
	}
	return "platform_capture"
}

func captureBoundsUnit() string {
	switch runtime.GOOS {
	case "darwin":
		return "cef_views_parent_DIP"
	case "linux":
		return "x11_parent_physical_pixels"
	default:
		return "screen_physical_pixels"
	}
}
