//go:build windows

package shell

import (
	"errors"
	"fmt"
	"log/slog"

	"github.com/jeffpierce/gormlin/internal/seam"
)

type WindowState string

const (
	WindowStateUnavailable WindowState = "unavailable"
	WindowStateFailed      WindowState = "failed"
	WindowStateUnsupported WindowState = "unsupported"
	WindowStateNormal      WindowState = "normal"
	WindowStateMinimized   WindowState = "minimized"
	WindowStateMaximized   WindowState = "maximized"
	WindowStateClosed      WindowState = "closed"
)

type WindowStateError struct {
	Operation string
	Observed  WindowState
	Cause     error
}

func (e *WindowStateError) Error() string {
	if e == nil {
		return "<nil>"
	}
	if e.Cause == nil {
		return fmt.Sprintf("shell: window state operation %q failed", e.Operation)
	}
	return fmt.Sprintf("shell: window state operation %q failed: %v", e.Operation, e.Cause)
}

func (e *WindowStateError) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.Cause
}

var errWindowStateGone = errors.New("shell window is not live")

func (s *Shell) Minimize() error { return s.cefViewsWindowAction("minimize", WindowStateMinimized) }
func (s *Shell) Maximize() error { return s.cefViewsWindowAction("maximize", WindowStateMaximized) }
func (s *Shell) Restore() error  { return s.cefViewsWindowAction("restore", WindowStateNormal) }

func (s *Shell) ReadState() (WindowState, error) {
	if s == nil {
		return WindowStateUnavailable, &WindowStateError{Operation: "read_state", Observed: WindowStateUnavailable, Cause: errWindowStateGone}
	}
	return s.readCEFViewsWindowState()
}

// CEF Views owns document drag regions; there is no second Win32 move host.
func (s *Shell) BeginMove() error {
	return &WindowStateError{Operation: "begin_move", Observed: WindowStateUnsupported,
		Cause: fmt.Errorf("CEF Views uses document draggable regions")}
}

func logWindowStateReceipt(s *Shell, operation string, observed WindowState, err error) {
	fields := []any{"operation", operation, "observed_state", string(observed)}
	if err != nil {
		fields = append(fields, "error", err.Error())
	}
	if s != nil {
		s.logReceipt("shell.window.state", fields...)
		return
	}
	fields = append([]any{seam.LogKeyModule, string(seam.ModuleShell), "receipt", true}, fields...)
	slog.Info("shell.window.state", fields...)
}
