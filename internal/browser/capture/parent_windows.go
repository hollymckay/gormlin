//go:build windows && cgo

package capture

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"image/png"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"syscall"
	"time"
)

var workerSlot = make(chan struct{}, 1)

type limitedBuffer struct {
	bytes.Buffer
	limit int
}

type tailBuffer struct {
	bytes []byte
	limit int
}

func (b *tailBuffer) Write(p []byte) (int, error) {
	if len(p) >= b.limit {
		b.bytes = append(b.bytes[:0], p[len(p)-b.limit:]...)
		return len(p), nil
	}
	if excess := len(b.bytes) + len(p) - b.limit; excess > 0 {
		copy(b.bytes, b.bytes[excess:])
		b.bytes = b.bytes[:len(b.bytes)-excess]
	}
	b.bytes = append(b.bytes, p...)
	return len(p), nil
}

func (b *limitedBuffer) Write(p []byte) (int, error) {
	if len(p) > b.limit-b.Len() {
		return 0, fmt.Errorf("capture worker output exceeds limit")
	}
	return b.Buffer.Write(p)
}

// Capture isolates all WinRT/driver calls in an owned hidden process. The
// deadline includes queue admission, IPC and process reaping; no GUI thread
// waits on a driver, and no abandoned native thread accumulates in the host.
func Capture(ctx context.Context, childHWND uintptr, ownerPID uint32) (Result, error) {
	return captureWindow(ctx, childHWND, 0, ownerPID)
}

// CaptureHidden reads childHWND while it is lent to stageHWND, the cloaked
// window of a hidden page. The worker reads that window or refuses: never the
// shell, the screen or another window.
func CaptureHidden(ctx context.Context, childHWND, stageHWND uintptr, ownerPID uint32, _ MainDispatch) (Result, error) {
	if stageHWND == 0 {
		return Result{}, &Error{Code: "invalid_target", Stage: "stage_identity"}
	}
	return captureWindow(ctx, childHWND, stageHWND, ownerPID)
}

func captureWindow(ctx context.Context, childHWND, stageHWND uintptr, ownerPID uint32) (Result, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if childHWND == 0 || ownerPID == 0 || ownerPID != uint32(os.Getpid()) {
		return Result{}, &Error{Code: "invalid_target", Stage: "parent_identity"}
	}
	ctx, cancel := context.WithTimeout(ctx, 7*time.Second)
	defer cancel()
	select {
	case workerSlot <- struct{}{}:
		defer func() { <-workerSlot }()
	case <-ctx.Done():
		return Result{}, &Error{Code: "cancelled", Stage: "worker_admission"}
	}
	executable, err := os.Executable()
	if err != nil {
		return Result{}, err
	}
	raw, _ := json.Marshal(request{Version: 1, ChildHWND: uint64(childHWND), OwnerPID: ownerPID, StageHWND: uint64(stageHWND)})
	cmd := exec.CommandContext(ctx, executable, workerArg)
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: 0x08000000}
	cmd.WaitDelay = 250 * time.Millisecond
	cmd.Stdin = bytes.NewReader(raw)
	out := &limitedBuffer{limit: maxResponseBytes}
	diagnostics := &tailBuffer{limit: 8192}
	cmd.Stdout = out
	cmd.Stderr = diagnostics
	started := time.Now()
	err = cmd.Run()
	slog.Info("browser capture worker settled", "module", "browser", "owner_pid", ownerPID, "child_hwnd", childHWND, "elapsed_ms", time.Since(started).Milliseconds(), "output_bytes", out.Len(), "process_error", err)
	if ctx.Err() != nil {
		code := "cancelled"
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			code = "timeout"
		}
		return Result{}, &Error{Code: code, Stage: "worker_process"}
	}
	var reply response
	dec := json.NewDecoder(bytes.NewReader(out.Bytes()))
	dec.DisallowUnknownFields()
	if decodeErr := dec.Decode(&reply); decodeErr != nil {
		logUndecodableResponse(out.Bytes())
		processError := "worker exit status 0; response was undecodable"
		if err != nil {
			processError = err.Error()
		}
		return Result{}, &Error{Code: "worker_protocol", Stage: "decode_response", ProcessError: processError, WorkerStderrTail: string(diagnostics.bytes)}
	}
	var trailing any
	if dec.Decode(&trailing) != io.EOF || reply.Version != 1 || (reply.Result == nil) == (reply.Error == nil) {
		return Result{}, &Error{Code: "worker_protocol", Stage: "response_envelope"}
	}
	if reply.Error != nil {
		return Result{}, reply.Error
	}
	if err != nil {
		return Result{}, &Error{Code: "worker_failed", Stage: "process_exit"}
	}
	r := *reply.Result
	if err = validateResult(r, childHWND, ownerPID); err != nil {
		return Result{}, err
	}
	if ctx.Err() != nil {
		code := "cancelled"
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			code = "timeout"
		}
		return Result{}, &Error{Code: code, Stage: "response_validation"}
	}
	return r, nil
}

func validateResult(r Result, hwnd uintptr, pid uint32) error {
	m := r.Metadata
	valid := r.Width > 0 && r.Height > 0 && r.Width <= 8192 && r.Height <= 8192 && int64(r.Width)*int64(r.Height) <= maxPixels && len(r.PNG) > 0 && len(r.PNG) <= maxPNGBytes
	valid = valid && m.Source == "windows-graphics-capture" && m.ChildHWND == uint64(hwnd) && m.OwnerPID == pid && m.ShellHWND != 0 && m.Before == m.After && !m.StartedAt.IsZero() && !m.CompletedAt.Before(m.StartedAt)
	valid = valid && m.Before.Crop.Width == r.Width && m.Before.Crop.Height == r.Height && m.NativeSessionStart100ns > 0 && m.NativeFrameTimestamp100ns >= m.NativeSessionStart100ns
	if !valid {
		return &Error{Code: "worker_protocol", Stage: "result_metadata"}
	}
	config, err := png.DecodeConfig(bytes.NewReader(r.PNG))
	if err != nil || config.Width != r.Width || config.Height != r.Height {
		return &Error{Code: "worker_protocol", Stage: "png_dimensions"}
	}
	return nil
}
