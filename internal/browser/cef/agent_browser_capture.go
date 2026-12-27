//go:build windows || darwin || linux

package cef

// agent_browser_capture.go covers agent frame capture.

/*
#include "shim.h"
int shim_agent_frame_max_bytes(void);
int shim_agent_frame_target_live(int handle);
int shim_agent_frame_store(int handle, const void* bgra, int width, int height);
int shim_agent_bench_open(void);
void shim_agent_bench_retire(int handle);
*/
import "C"

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"image"
	"image/png"
	"time"
	"unsafe"

	"github.com/jeffpierce/gormlin/internal/browser/capture"
)

type agentFrame struct {
	width, height int
	seq           uint64
	bgra          []byte
}

// Capture returns the page as a PNG of the browser's own view, taken from a
// frame painted after this call began. No window, screen or compositor of the
// operator is involved.
func (s *AgentSession) Capture(ctx context.Context) (capture.Result, error) {
	started := time.Now().UTC()
	floor, err := s.frameSeq(ctx)
	if err != nil {
		return capture.Result{}, err
	}
	if err := s.windowlessCall(ctx, func() error {
		if C.shim_agent_invalidate(C.int(s.handle)) == 0 {
			return &DispatchError{Code: "agent_browser_gone", Cause: fmt.Errorf("cef: agent browser %d is closed (invalidate)", s.handle)}
		}
		return nil
	}); err != nil {
		return capture.Result{}, err
	}
	deadline := time.NewTimer(agentFrameWait)
	defer deadline.Stop()
	for {
		frame, ok, err := s.readFrame(ctx, floor)
		if err != nil {
			return capture.Result{}, err
		}
		if ok {
			return encodeAgentFrame(frame, s.handle, started)
		}
		select {
		case <-time.After(50 * time.Millisecond):
		case <-deadline.C:
			return capture.Result{}, errors.New("cef: agent browser painted no new frame within the capture wait")
		case <-ctx.Done():
			return capture.Result{}, ctx.Err()
		}
	}
}

// frameSeq is the sequence of the stored frame, zero before the first paint.
func (s *AgentSession) frameSeq(ctx context.Context) (uint64, error) {
	var seq uint64
	err := s.windowlessCall(ctx, func() error {
		var w, h C.int
		var n C.ulonglong
		if C.shim_agent_frame_info(C.int(s.handle), &w, &h, &n) != 0 {
			seq = uint64(n)
		}
		return nil
	})
	return seq, err
}

// readFrame copies the stored frame when its sequence is above floor; a gone
// target reads as no frame, so Capture still ends on its own wait.
func (s *AgentSession) readFrame(ctx context.Context, floor uint64) (agentFrame, bool, error) {
	f, ok, err := newerAgentFrame(ctx, s.windowlessCall, C.int(s.handle), floor)
	if errors.Is(err, ErrAgentFrameTargetGone) {
		return agentFrame{}, false, nil
	}
	return agentFrame{width: f.Width, height: f.Height, seq: f.Seq, bgra: f.BGRA}, ok, err
}

// agentFrameMaxBytes is shim_agent_browser.c#SHIM_AGENT_FRAME_MAX_BYTES, read once so the two cannot drift.
var agentFrameMaxBytes = int(C.shim_agent_frame_max_bytes())

// ErrAgentFrameTargetGone means the agent browser has retired, so no later read returns a frame.
var ErrAgentFrameTargetGone = errors.New("cef: agent browser target is gone")

// AgentFrame is one retained PET_VIEW paint, copied as packed BGRA into Go-owned storage.
type AgentFrame struct {
	Width, Height int
	Seq           uint64
	BGRA          []byte
}

// agentFrameBytes is 4*w*h when both are positive and within the frame cap;
// the division form cannot overflow.
func agentFrameBytes(w, h int) (int, bool) {
	if w <= 0 || h <= 0 || w > agentFrameMaxBytes/4/h {
		return 0, false
	}
	return 4 * w * h, true
}

// agentDispatch runs effect where paint runs: FetchSession.windowlessCall, or the bench's stand-in.
type agentDispatch func(ctx context.Context, effect func() error) error

// NewerFrame copies the retained paint when its sequence is above after. It
// starts no paint, invalidation or capture, and it is cancelled with ctx.
func (s *AgentSession) NewerFrame(ctx context.Context, after uint64) (AgentFrame, bool, error) {
	return newerAgentFrame(ctx, s.windowlessCall, C.int(s.handle), after)
}

// newerAgentFrame checks the live target, the sequence and the bounded size,
// then copies exactly that many bytes, all in one dispatched effect, so no
// native pointer leaves the call and no frame is read after retirement.
func newerAgentFrame(ctx context.Context, call agentDispatch, handle C.int, after uint64) (AgentFrame, bool, error) {
	var f AgentFrame
	var ok bool
	err := call(ctx, func() error {
		if C.shim_agent_frame_target_live(handle) == 0 {
			return ErrAgentFrameTargetGone
		}
		var w, h C.int
		var n C.ulonglong
		if C.shim_agent_frame_info(handle, &w, &h, &n) == 0 || uint64(n) <= after {
			return nil
		}
		size, valid := agentFrameBytes(int(w), int(h))
		if !valid {
			return fmt.Errorf("cef: agent browser %d frame %dx%d exceeds the %d-byte frame cap", int(handle), int(w), int(h), agentFrameMaxBytes)
		}
		buf := make([]byte, size)
		if C.shim_agent_frame_copy(handle, (*C.uchar)(unsafe.Pointer(&buf[0])), C.int(size)) == 0 {
			return fmt.Errorf("cef: agent browser %d frame copy failed", int(handle))
		}
		f, ok = AgentFrame{Width: int(w), Height: int(h), Seq: uint64(n), BGRA: buf}, true
		return nil
	})
	return f, ok, err
}

func encodeAgentFrame(f agentFrame, handle Handle, started time.Time) (capture.Result, error) {
	img := image.NewNRGBA(image.Rect(0, 0, f.width, f.height))
	for i := 0; i+3 < len(f.bgra); i += 4 {
		img.Pix[i], img.Pix[i+1], img.Pix[i+2], img.Pix[i+3] = f.bgra[i+2], f.bgra[i+1], f.bgra[i], 255
	}
	var out bytes.Buffer
	if err := png.Encode(&out, img); err != nil {
		return capture.Result{}, fmt.Errorf("cef: agent browser %d frame PNG encode: %w", handle, err)
	}
	return capture.Result{PNG: out.Bytes(), Width: f.width, Height: f.height, Metadata: capture.Metadata{
		Source: "cef-offscreen-frame", BrowserID: int64(handle), StartedAt: started, CompletedAt: time.Now().UTC(),
		TimestampBasis: "host_request_interval; frame_painted_after_request",
		PixelFormat:    "PNG", ColorLimitation: "offscreen_paint_buffer; HDR_fidelity_unqualified",
		HostAnnotationsIncluded: false, OSCursorExcluded: true,
		Consistency: "frame_painted_after_request; DOM_and_pixels_not_atomic",
	}}, nil
}
