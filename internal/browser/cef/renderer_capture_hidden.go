//go:build windows || darwin || linux

package cef

/*
#include <stdlib.h>
#include "shim_hidden_capture.h"
#include "shim_page_frames.h"
*/
import "C"

import (
	"context"
	"errors"
	"fmt"
	"os"
	"runtime"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jeffpierce/gormlin/internal/browser/capture"
)

// pageFramesTimeout bounds the wait for the page's own animation frames. A page
// that draws none, as one held by a dialog, is refused: its window may be blank.
const pageFramesTimeout = time.Second

// hiddenLeavingTimeout bounds the wait for the system to report a page that was
// just taken off the screen as unseen (macOS). Its own frames decide after that.
const hiddenLeavingTimeout = 250 * time.Millisecond

// captureHidden takes the screenshot when handle's page is not on screen;
// hidden is false when it is, and nothing was touched. Such a page has no pixels
// to read, so it is lent to a place nobody sees (shim_hidden_capture.h), drawn
// there by Chromium, read, and put back; this returns once it is back. The
// picture counts only when this capture itself put the page back: one that was
// taken back meanwhile, to show, move or close it, is thrown away.
func (h *Host) captureHidden(ctx context.Context, handle Handle, page uint64) (result capture.Result, hidden bool, err error) {
	if hidden, err = h.pageHidden(ctx, handle); err != nil || !hidden {
		return result, hidden, err
	}
	hold, err := capture.HoldHidden(ctx, uintptr(page))
	if err != nil {
		return result, true, err
	}
	defer hold.Close()
	started := time.Now()
	var lent C.shim_hidden_capture_t
	var code C.int
	defer func() {
		back := h.returnHidden(handle) // always: a begin that was given up may still have run
		if code == C.SHIM_HIDDEN_CAPTURE_STARTED && back != C.SHIM_HIDDEN_CAPTURE_RETURNED {
			err = &capture.Error{Code: "target_changed", Stage: "hidden_capture_taken_back"}
		}
		h.log.Info("cef.capture.hidden", "module", moduleBrowser, "receipt", true, "handle", handle,
			"width", int(lent.width), "height", int(lent.height), "lent_ms", time.Since(started).Milliseconds(), "error", err)
	}()
	mode := C.int(C.SHIM_HIDDEN_CAPTURE_LEND)
	for {
		if err = h.DoContext(ctx, func() error {
			code = C.shim_hidden_capture_begin(C.int(handle), mode, &lent)
			return nil
		}); err != nil {
			return result, true, err
		}
		if code != C.SHIM_HIDDEN_CAPTURE_LEAVING {
			break
		}
		if time.Since(started) > hiddenLeavingTimeout {
			mode = C.SHIM_HIDDEN_CAPTURE_LEND_LEAVING
		}
		time.Sleep(5 * time.Millisecond)
	}
	if err = hiddenCaptureRefusal(code, &lent); err != nil {
		return result, true, err
	}
	if err = h.awaitPageFrames(ctx, handle); err != nil {
		return result, true, &capture.Error{Code: "page_not_drawn", Stage: "hidden_page_frames", ProcessError: err.Error()}
	}
	if err = hold.Settle(ctx); err != nil {
		return result, true, err
	}
	for range 2 { // the Windows capture process now and then crashes in the system's capture code before it answers
		result, err = capture.CaptureHidden(ctx, uintptr(page), uintptr(lent.stage), uint32(os.Getpid()), h.DoContext)
		var died *capture.Error
		if !errors.As(err, &died) || died.Stage != "decode_response" {
			break
		}
	}
	return result, true, err
}

// pageHidden refuses a hidden Secure page. A page this cannot place is left to
// the ordinary capture, which names its own refusal.
func (h *Host) pageHidden(ctx context.Context, handle Handle) (bool, error) {
	hidden := false
	err := h.DoContext(ctx, func() error {
		var page C.shim_hidden_capture_t
		switch code := C.shim_hidden_capture_begin(C.int(handle), C.SHIM_HIDDEN_CAPTURE_PROBE, &page); code {
		case C.SHIM_HIDDEN_CAPTURE_STARTED:
			hidden = true
		case C.SHIM_HIDDEN_CAPTURE_SECURE:
			hidden = true
			return hiddenCaptureRefusal(code, &page)
		}
		return nil
	})
	return hidden, err
}

// returnHidden puts the page back, whatever became of the caller's context, and
// answers what shim_hidden_capture_end did. It goes on until the page is back:
// a full command queue is asked again, quitting does not refuse it, and a step
// that failed is tried again.
func (h *Host) returnHidden(handle Handle) C.int {
	back := C.int(C.SHIM_HIDDEN_CAPTURE_ALREADY_BACK) // also when the app has closed its pages
	logged := false
	for {
		var cause string
		err := h.doDuringShutdown(context.Background(), func() error {
			back = C.shim_hidden_capture_end(C.int(handle))
			cause = hiddenReturnFailure
			return nil
		})
		if err == nil && back != C.SHIM_HIDDEN_CAPTURE_RETURN_FAILED || err != nil && !errors.Is(err, ErrHostBusy) {
			return back
		}
		if err == nil && !logged {
			logged = true
			h.log.Error("cef.capture.hidden_return_failed", "module", moduleBrowser, "receipt", true,
				"handle", handle, "effect", "tried_again_until_the_page_is_back; no_other_capture_starts", "cause", cause)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// hiddenReturnFailure is the step the last failed way back stopped at. UI thread.
var hiddenReturnFailure string

//export goCefHiddenCaptureStuck
func goCefHiddenCaptureStuck(step *C.char, nativeError C.uint) {
	hiddenReturnFailure = fmt.Sprintf("%s native_error=%d", C.GoString(step), uint32(nativeError))
}

func hiddenCaptureRefusal(code C.int, page *C.shim_hidden_capture_t) error {
	switch code {
	case C.SHIM_HIDDEN_CAPTURE_STARTED:
		return nil
	case C.SHIM_HIDDEN_CAPTURE_NOT_HIDDEN:
		return &capture.Error{Code: "target_changed", Stage: "hidden_capture_begin"}
	case C.SHIM_HIDDEN_CAPTURE_SECURE:
		return &capture.Error{Code: "secure_page", Stage: "hidden_capture_refused"}
	}
	return &capture.Error{Code: "target_unavailable", Stage: "hidden_capture_" + C.GoString(page.step), HRESULT: uint32(page.native_error)}
}

// pageFramesWaiters is keyed by request; the reply arrives on the UI thread.
var pageFramesWaiters sync.Map
var pageFramesSequence atomic.Uint64

// awaitPageFrames returns nil once the page has drawn animation frames, which it
// only does while Chromium shows it (shim_page_frames_render.c).
func (h *Host) awaitPageFrames(ctx context.Context, handle Handle) error {
	ctx, cancel := context.WithTimeout(ctx, pageFramesTimeout)
	defer cancel()
	request := fmt.Sprintf("frames-%d", pageFramesSequence.Add(1))
	drawn := make(chan struct{})
	pageFramesWaiters.Store(request, drawn)
	defer pageFramesWaiters.Delete(request)
	units := utf16Units(request)
	err := h.DoContext(ctx, func() error {
		if C.shim_page_frames_request(C.int(handle), u16ptr(units), C.int(len(units))) == 0 {
			return errors.New("page cannot be asked for animation frames")
		}
		runtime.KeepAlive(units)
		return nil
	})
	if err != nil {
		return err
	}
	select {
	case <-drawn:
		return nil
	case <-ctx.Done():
		return fmt.Errorf("page drew no animation frames: %w", ctx.Err())
	}
}

//export goCefPageFrames
func goCefPageFrames(_ C.int, request *C.ushort, length C.int) {
	if waiter, ok := pageFramesWaiters.LoadAndDelete(decodeUTF16(request, length)); ok {
		close(waiter.(chan struct{}))
	}
}
