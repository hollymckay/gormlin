//go:build windows || darwin || linux

package cef

// #include "shim.h"
import "C"

import (
	"context"
	"errors"
	"fmt"
	"runtime"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jeffpierce/gormlin/internal/seam"
)

type ReadContext = seam.BrowserReadContext

type ReadResult struct {
	RequestID string
	Context   ReadContext
	Value     string
}

type ReadError struct {
	Code      string
	RequestID string
	// ObservedBytes/LimitBytes: the size cap that refused the read. Cause: why the shim refused it (ax_refusal.go).
	ObservedBytes, LimitBytes int
	Cause                     string
}

// ReadSize reports the refused result size and the cap it exceeded (0, 0 when
// the refusal was not about size).
func (e *ReadError) ReadSize() (observed, limit int) {
	if e == nil {
		return 0, 0
	}
	return e.ObservedBytes, e.LimitBytes
}

func (e *ReadError) Error() string {
	if e == nil {
		return "<nil>"
	}
	return "cef read: " + e.Code
}

func (e *ReadError) ReadErrorCode() string {
	if e == nil {
		return ""
	}
	return e.Code
}

type readReply struct {
	result ReadResult
	err    error
}

type readPending struct {
	handle   Handle
	expected *ReadContext
	done     chan readReply
	quiet    bool // part of a larger read: receipts at DEBUG (read_quiet.go)
}

type readState struct {
	mu      sync.Mutex
	pending map[string]*readPending
	input   map[Handle]*inputDelivery
	shown   map[Handle]shownDocument // main-frame document per tab (input_document.go)
}

var readGlobalSequence atomic.Uint64

func stateForRead(h *Host) *readState {
	if h == nil {
		return nil
	}
	h.reads.mu.Lock()
	if h.reads.pending == nil {
		h.reads.pending = make(map[string]*readPending)
	}
	h.reads.mu.Unlock()
	return &h.reads
}

func (h *Host) ReadContextEval(ctx context.Context, handle Handle,
	expected *ReadContext, expression string) (ReadResult, error) {
	return h.readContextEval(ctx, handle, expected, expression, false)
}

// ReadBundledScriptEval admits only a host-bundled script at a fully pinned
// renderer context. Ordinary page reads retain the smaller expression limit.
func (h *Host) ReadBundledScriptEval(ctx context.Context, handle Handle,
	expected *ReadContext, expression string) (ReadResult, error) {
	return h.readContextEval(ctx, handle, expected, expression, true)
}

func (h *Host) readContextEval(ctx context.Context, handle Handle,
	expected *ReadContext, expression string, bundled bool) (ReadResult, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return ReadResult{}, &ReadError{Code: readCodeForContext(err)}
	}
	if h == nil || handle <= 0 {
		return ReadResult{}, &ReadError{Code: "unavailable"}
	}
	// A renderer-owned read cannot be answered by a renderer that is gone, and
	// waiting out the 5s deadline would report "timeout" for a known cause.
	if _, fenced := h.RendererGone(handle); fenced {
		return ReadResult{}, &ReadError{Code: RendererGoneCode}
	}
	if bundled && expected == nil {
		return ReadResult{}, &ReadError{Code: "invalid_request"}
	}
	if expected != nil {
		copyExpected := *expected
		if !copyExpected.Valid() || copyExpected.BrowserID > (1<<31-1) {
			return ReadResult{}, &ReadError{Code: "invalid_request"}
		}
		expected = &copyExpected
	}
	expressionUnits := utf16Units(expression)
	limit := 64 * 1024
	if bundled {
		limit = 1024 * 1024
	}
	if len(expressionUnits) == 0 || len(expressionUnits) > limit {
		return ReadResult{}, &ReadError{Code: "invalid_request"}
	}
	state := stateForRead(h)
	state.mu.Lock()
	if len(state.pending) >= 64 {
		state.mu.Unlock()
		return ReadResult{}, &ReadError{Code: "busy"}
	}
	op := fmt.Sprintf("read-%d", readGlobalSequence.Add(1))
	p := &readPending{handle: handle, expected: expected, done: make(chan readReply, 1), quiet: QuietReadReceipts(ctx)}
	state.pending[op] = p
	state.mu.Unlock()
	h.log.Log(ctx, readReceiptLevel(p.quiet, false), "cef.read.reserved", "module", moduleBrowser, "receipt", true,
		"request_id", op, "handle", handle, "expected_context", expected != nil)
	requestUnits := utf16Units(op)
	frame, renderer, contextID := []uint16(nil), []uint16(nil), []uint16(nil)
	expectedBrowser, bundledFlag := 0, 0
	if expected != nil {
		expectedBrowser = int(expected.BrowserID)
		frame, renderer, contextID = utf16Units(expected.FrameID),
			utf16Units(expected.RendererID), utf16Units(expected.ContextID)
	}
	callCtx, cancel := readDeadline(ctx)
	defer cancel()
	if bundled {
		bundledFlag = 1
	}
	err := h.DoContext(callCtx, func() error {
		rc := C.shim_read_context_eval(C.int(handle), u16ptr(requestUnits),
			C.int(len(requestUnits)), C.int(expectedBrowser), u16ptr(frame),
			C.int(len(frame)), u16ptr(renderer), C.int(len(renderer)),
			u16ptr(contextID), C.int(len(contextID)), u16ptr(expressionUnits),
			C.int(len(expressionUnits)), C.int(bundledFlag))
		runtime.KeepAlive(requestUnits)
		runtime.KeepAlive(frame)
		runtime.KeepAlive(renderer)
		runtime.KeepAlive(contextID)
		runtime.KeepAlive(expressionUnits)
		switch int(rc) {
		case 0:
			return nil
		case 2:
			return &ReadError{Code: "stale_context"}
		case 3:
			return &ReadError{Code: "invalid_request"}
		case 4:
			return &ReadError{Code: "busy"}
		case 5:
			return &ReadError{Code: "fetch_replacing"}
		default:
			return &ReadError{Code: "unavailable"}
		}
	})
	h.log.Log(ctx, readReceiptLevel(p.quiet, err != nil), "cef.read.dispatched", "module", moduleBrowser, "receipt", true,
		"request_id", op, "accepted", err == nil)
	if err != nil {
		finishRead(state, op)
		var readErr *ReadError
		if errors.As(err, &readErr) {
			readErr.RequestID = op
			return ReadResult{}, readErr
		}
		code := "unavailable"
		switch {
		case errors.Is(err, context.DeadlineExceeded):
			code = "timeout"
		case errors.Is(err, context.Canceled):
			code = "cancelled"
		case errors.Is(err, ErrHostClosed):
			code = "closed"
		case errors.Is(err, ErrHostBusy):
			code = "busy"
		}
		return ReadResult{}, &ReadError{Code: code, RequestID: op}
	}
	select {
	case reply := <-p.done:
		finishRead(state, op)
		return reply.result, reply.err
	case <-callCtx.Done():
		finishRead(state, op)
		return ReadResult{}, &ReadError{Code: readCodeForContext(callCtx.Err()), RequestID: op}
	case <-h.stopCh:
		finishRead(state, op)
		return ReadResult{}, &ReadError{Code: "closed", RequestID: op}
	case <-h.doneCh:
		finishRead(state, op)
		return ReadResult{}, &ReadError{Code: "closed", RequestID: op}
	}
}

func finishRead(state *readState, op string) {
	state.mu.Lock()
	delete(state.pending, op)
	state.mu.Unlock()
}

func readDeadline(ctx context.Context) (context.Context, context.CancelFunc) {
	limit := 5 * time.Second
	if deadline, ok := ctx.Deadline(); ok {
		remaining := time.Until(deadline)
		if remaining < limit {
			limit = remaining
		}
	}
	return context.WithTimeout(ctx, limit)
}

func readCodeForContext(err error) string {
	if errors.Is(err, context.DeadlineExceeded) {
		return "timeout"
	}
	return "cancelled"
}

//export goCefReadResult
func goCefReadResult(handle C.int, browserID C.int, operationID *C.ushort,
	operationLen C.int, ok C.int, frameID *C.ushort, frameLen C.int,
	rendererID *C.ushort, rendererLen C.int, contextID *C.ushort,
	contextLen C.int, value *C.ushort, valueLen C.int, errorCode *C.ushort,
	errorLen C.int) {
	h := getActiveHost()
	if h == nil {
		return
	}
	op := decodeUTF16(operationID, operationLen)
	state := stateForRead(h)
	state.mu.Lock()
	p, exists := state.pending[op]
	if !exists || p.handle != Handle(handle) {
		state.mu.Unlock()
		h.log.Info("cef.read.reply.dropped", "module", moduleBrowser, "receipt", true,
			"request_id", op, "reason", "no_matching_pending_request")
		return
	}
	actual := ReadContext{BrowserID: int64(browserID), FrameID: decodeUTF16(frameID, frameLen), RendererID: decodeUTF16(rendererID, rendererLen), ContextID: decodeUTF16(contextID, contextLen)}
	if !actual.Valid() && (ok == 0 || actual.BrowserID <= 0 || actual.FrameID == "") {
		state.mu.Unlock()
		return
	}
	reply := readReply{result: ReadResult{RequestID: op, Context: actual}}
	h.log.Log(context.Background(), readReceiptLevel(p.quiet, ok != 0), "cef.read.reply", "module", moduleBrowser, "receipt", true,
		"request_id", op, "browser_id", actual.BrowserID, "frame_id", actual.FrameID,
		"renderer_id", actual.RendererID, "context_id", actual.ContextID,
		"error_status", int(ok), "utf16_units", int(valueLen))
	if ok == 0 {
		if p.expected != nil && *p.expected != actual {
			state.mu.Unlock()
			return
		}
		state.show(p.handle, actual)
		reply.result.Value = decodeUTF16(value, valueLen)
	} else {
		code := decodeUTF16(errorCode, errorLen)
		if code == "" {
			code = "unavailable"
		}
		reply.err = &ReadError{Code: code, RequestID: op}
	}
	select {
	case p.done <- reply:
	default:
	}
	state.mu.Unlock()
}
