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

// A page that is not on screen has no pixels to read. For one screenshot it is
// lent to a place nobody sees (shim_hidden_capture.h), drawn there by Chromium,
// read, and put back. One page is lent at a time.
var hiddenCaptureSlot = make(chan struct{}, 1)

// pageFramesTimeout bounds the wait for the page's own animation frames. A page
// that draws none, as one held by a dialog, is refused: its window may be blank.
const pageFramesTimeout = time.Second

// hiddenLeavingTimeout bounds the wait for the system to report a page that was
// just taken off the screen as unseen (macOS). Its own frames decide after that.
const hiddenLeavingTimeout = 250 * time.Millisecond

// hiddenReturnTimeout bounds the wait for a lent page to be back, not the way back.
const hiddenReturnTimeout = 2 * time.Second

// captureHidden takes the screenshot when handle's page is not on screen;
// hidden is false when it is, and nothing was touched. A picture counts only
// when this capture itself put the page back: one that was taken back meanwhile,
// to show, move or close it, is thrown away. again says it is worth another try.
func (h *Host) captureHidden(ctx context.Context, handle Handle, page uint64, allowed func() error) (result capture.Result, hidden, again bool, err error) {
	if hidden, err = h.pageHidden(ctx, handle); err != nil || !hidden {
		return result, hidden, false, err
	}
	select {
	case hiddenCaptureSlot <- struct{}{}:
		defer func() { <-hiddenCaptureSlot }()
	case <-ctx.Done():
		return result, true, false, &capture.Error{Code: "timeout", Stage: "hidden_capture_admission"}
	}
	hold, err := capture.HoldHidden(ctx, uintptr(page))
	if err != nil {
		return result, true, false, err
	}
	defer hold.Close()
	started := time.Now()
	var lent C.shim_hidden_capture_t
	var code C.int
	mode := C.int(C.SHIM_HIDDEN_CAPTURE_LEND)
	for {
		if err = h.DoContext(ctx, func() error {
			if err := allowed(); err != nil {
				return err
			}
			code = C.shim_hidden_capture_begin(C.int(handle), mode, &lent)
			return nil
		}); err != nil {
			h.returnHidden(handle) // the dispatch may still have run
			return result, true, false, err
		}
		if code != C.SHIM_HIDDEN_CAPTURE_LEAVING {
			break
		}
		if time.Since(started) > hiddenLeavingTimeout {
			mode = C.SHIM_HIDDEN_CAPTURE_LEND_LEAVING
		}
		time.Sleep(5 * time.Millisecond)
	}
	leaving := time.Since(started)
	if code == C.SHIM_HIDDEN_CAPTURE_NOT_HIDDEN {
		return result, true, true, &capture.Error{Code: "target_changed", Stage: "hidden_capture_begin"}
	}
	if err = hiddenCaptureRefusal(code, &lent); err != nil {
		return result, true, false, err
	}
	defer func() {
		back := h.returnHidden(handle)
		if back == C.SHIM_HIDDEN_CAPTURE_RETURN_FAILED {
			again, err = false, &capture.Error{Code: "page_not_returned", Stage: "hidden_capture_return"}
		} else if back == C.SHIM_HIDDEN_CAPTURE_ALREADY_BACK {
			again = true
			if err == nil {
				err = &capture.Error{Code: "target_changed", Stage: "hidden_capture_taken_back"}
			}
		}
		h.log.Info("cef.capture.hidden", "module", moduleBrowser, "receipt", true, "handle", handle,
			"page", page, "stage", uint64(lent.stage), "width", int(lent.width), "height", int(lent.height),
			"lent_ms", time.Since(started).Milliseconds(), "taken_back", back == C.SHIM_HIDDEN_CAPTURE_ALREADY_BACK, "error", err)
	}()
	framesErr := h.awaitPageFrames(ctx, handle)
	h.log.Debug("cef.capture.hidden_page_frames", "module", moduleBrowser, "handle", handle,
		"left_screen_ms", leaving.Milliseconds(), "elapsed_ms", time.Since(started).Milliseconds(), "cause", framesErr)
	if framesErr != nil {
		return result, true, false, &capture.Error{Code: "page_not_drawn", Stage: "hidden_page_frames", ProcessError: framesErr.Error()}
	}
	if err = hold.Settle(ctx); err != nil {
		return result, true, false, err
	}
	if err = allowed(); err != nil {
		return result, true, false, err
	}
	result, err = capture.CaptureHidden(ctx, uintptr(page), uintptr(lent.stage), uint32(os.Getpid()), h.DoContext)
	// The Windows capture process now and then crashes in the system's capture code before it answers.
	var died *capture.Error
	return result, true, errors.As(err, &died) && died.Stage == "decode_response", err
}

// pageHidden refuses a hidden Secure page. A page this cannot place is left to
// the ordinary capture, which names its own refusal.
func (h *Host) pageHidden(ctx context.Context, handle Handle) (bool, error) {
	hidden := false
	err := h.DoContext(ctx, func() error {
		var page C.shim_hidden_capture_t
		switch code := C.shim_hidden_capture_begin(C.int(handle), C.SHIM_HIDDEN_CAPTURE_PROBE, &page); code {
		case C.SHIM_HIDDEN_CAPTURE_STARTED, C.SHIM_HIDDEN_CAPTURE_BUSY: // busy: its turn comes
			hidden = true
		case C.SHIM_HIDDEN_CAPTURE_SECURE:
			hidden = true
			return hiddenCaptureRefusal(code, &page)
		}
		return nil
	})
	return hidden, err
}

// nowHidden says that handle's page may be captured as a hidden one from here on.
func (h *Host) nowHidden(ctx context.Context, handle Handle) bool {
	hidden, err := h.pageHidden(ctx, handle)
	return hidden && err == nil
}

// returnHidden puts the page back, whatever became of the caller's context, and
// answers what shim_hidden_capture_end did. A full command queue is asked again
// and quitting does not refuse it; after hiddenReturnTimeout the caller goes on
// with a failure while the page still goes back as soon as it can.
func (h *Host) returnHidden(handle Handle) C.int {
	done := make(chan C.int, 1)
	go func() {
		back := C.int(C.SHIM_HIDDEN_CAPTURE_ALREADY_BACK) // also when the app has closed its pages
		for errors.Is(h.doDuringShutdown(context.Background(), func() error {
			back = C.shim_hidden_capture_end(C.int(handle))
			return nil
		}), ErrHostBusy) {
			time.Sleep(5 * time.Millisecond)
		}
		done <- back
	}()
	select {
	case back := <-done:
		return back
	case <-time.After(hiddenReturnTimeout):
		h.log.Error("cef.capture.hidden_return_failed", "module", moduleBrowser, "receipt", true,
			"handle", handle, "effect", "page_goes_back_when_the_ui_thread_answers", "cause", "timeout")
		return C.SHIM_HIDDEN_CAPTURE_RETURN_FAILED
	}
}

//export goCefHiddenCaptureStuck
func goCefHiddenCaptureStuck(handle C.int, step *C.char, nativeError C.uint) {
	if h := getActiveHost(); h != nil {
		h.log.Error("cef.capture.hidden_return_failed", "module", moduleBrowser, "receipt", true,
			"handle", int(handle), "effect", "page_stays_hidden_until_the_browser_panel_places_it",
			"cause", C.GoString(step), "native_error", uint32(nativeError))
	}
}

func hiddenCaptureRefusal(code C.int, page *C.shim_hidden_capture_t) error {
	switch code {
	case C.SHIM_HIDDEN_CAPTURE_STARTED:
		return nil
	case C.SHIM_HIDDEN_CAPTURE_SECURE:
		return &capture.Error{Code: "secure_page", Stage: "hidden_capture_refused"}
	case C.SHIM_HIDDEN_CAPTURE_BUSY:
		return &capture.Error{Code: "busy", Stage: "hidden_capture_not_returned"}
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
