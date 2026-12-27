//go:build windows || darwin || linux

package cef

// agent_browser_bench.go covers frame benchmark surface.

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
	"context"
	"errors"
	"sync/atomic"
	"unsafe"
)

// The native store results mirror shim_agent_browser.c#SHIM_AGENT_FRAME_STORED and its siblings.
const (
	AgentFrameStored   = 1
	AgentFrameGone     = 0
	AgentFrameInvalid  = -1
	AgentFrameOverCap  = -2
	AgentFrameNoMemory = -3
)

// AgentFrameBench is a native agent slot with no CEF browser, for offline
// tests: it runs the production frame store, copy and NewerFrame through
// dispatch, which stands in for the CEF UI thread and must run one effect at a
// time; cgo is unavailable in test files, so cmd/gormlin's tests reach it here.
type AgentFrameBench struct {
	handle   C.int
	dispatch agentDispatch
	retired  atomic.Bool // set by the dispatched retire, so a second Retire frees no reused handle
}

// NewAgentFrameBench opens the bench slot on dispatch.
func NewAgentFrameBench(ctx context.Context, dispatch func(context.Context, func() error) error) (*AgentFrameBench, error) {
	b := &AgentFrameBench{dispatch: dispatch}
	err := dispatch(ctx, func() error {
		if b.handle = C.shim_agent_bench_open(); b.handle <= 0 {
			return errors.New("cef: agent frame bench slot allocation failed")
		}
		return nil
	})
	return b, err
}

// agentCInt reports whether v survives conversion to C int unchanged.
func agentCInt(v int) bool { return int(C.int(v)) == v }

// Paint stores bgra as the paint callback does and returns the native
// AgentFrameStore result; a nil bgra passes a null pointer. Dimensions that
// a C int cannot carry, or a slice shorter than a within-cap frame, are
// AgentFrameInvalid before any pointer crosses, because native reads 4*w*h bytes.
func (b *AgentFrameBench) Paint(ctx context.Context, bgra []byte, w, h int) (int, error) {
	if !agentCInt(w) || !agentCInt(h) {
		return AgentFrameInvalid, nil
	}
	if need, ok := agentFrameBytes(w, h); ok && bgra != nil && len(bgra) < need {
		return AgentFrameInvalid, nil
	}
	var res C.int
	err := b.dispatch(ctx, func() error {
		var p unsafe.Pointer
		if len(bgra) > 0 {
			p = unsafe.Pointer(&bgra[0])
		}
		res = C.shim_agent_frame_store(b.handle, p, C.int(w), C.int(h))
		return nil
	})
	return int(res), err
}

// Copy runs the native copy into dst with the stated capacity and returns
// its result; a nil dst passes a null pointer. A capacity that a C int cannot
// carry, or one above len(dst), is refused (0) before any pointer crosses.
func (b *AgentFrameBench) Copy(ctx context.Context, dst []byte, capacity int) (int, error) {
	if !agentCInt(capacity) || (dst != nil && capacity > len(dst)) {
		return 0, nil
	}
	var res C.int
	err := b.dispatch(ctx, func() error {
		var p *C.uchar
		if len(dst) > 0 {
			p = (*C.uchar)(unsafe.Pointer(&dst[0]))
		}
		res = C.shim_agent_frame_copy(b.handle, p, C.int(capacity))
		return nil
	})
	return int(res), err
}

// NewerFrame is AgentSession.NewerFrame on the bench slot.
func (b *AgentFrameBench) NewerFrame(ctx context.Context, after uint64) (AgentFrame, bool, error) {
	return newerAgentFrame(ctx, b.dispatch, b.handle, after)
}

// Retire frees the slot as native close does; a retired bench dispatches and frees nothing.
func (b *AgentFrameBench) Retire(ctx context.Context) error {
	if b.retired.Load() {
		return nil
	}
	return b.dispatch(ctx, func() error {
		if b.handle > 0 && b.retired.CompareAndSwap(false, true) {
			C.shim_agent_bench_retire(b.handle)
		}
		return nil
	})
}
