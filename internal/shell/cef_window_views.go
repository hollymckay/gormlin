//go:build darwin || linux

package shell

import (
	"context"
	"errors"
	"fmt"

	cef "github.com/jeffpierce/gormlin/internal/browser/cef"
)

type WindowState string

const (
	WindowStateUnavailable WindowState = "unavailable"
	WindowStateFailed      WindowState = "failed"
	WindowStateUnsupported WindowState = "unsupported"
	WindowStateHidden      WindowState = "hidden"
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
	return fmt.Sprintf("shell: window state operation %q failed: %v", e.Operation, e.Cause)
}
func (e *WindowStateError) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.Cause
}

func (s *Shell) ReadState() (WindowState, error) {
	host, _, ok := s.cefShell()
	if !ok {
		if s != nil {
			select {
			case <-s.done:
				return WindowStateClosed, s.Err()
			default:
			}
		}
		return WindowStateUnavailable, &WindowStateError{Operation: "read_state", Observed: WindowStateUnavailable,
			Cause: errors.New("CEF shell window is not attached")}
	}
	select {
	case <-host.WindowClosed():
		return WindowStateClosed, s.Err()
	default:
	}
	state, err := host.WindowState()
	if err != nil {
		select {
		case <-host.WindowClosed():
			return WindowStateClosed, s.Err()
		default:
		}
		return WindowStateFailed, &WindowStateError{Operation: "read_state", Observed: WindowStateFailed, Cause: err}
	}
	return mapCEFWindowState(state), nil
}

func mapCEFWindowState(state cef.WindowState) WindowState {
	switch {
	case state.Closed || !state.Present:
		return WindowStateClosed
	case state.Minimized:
		return WindowStateMinimized
	case state.Maximized:
		return WindowStateMaximized
	case state.Visible:
		return WindowStateNormal
	default:
		return WindowStateHidden
	}
}

func (s *Shell) windowAction(action string, wanted WindowState) error {
	host, _, ok := s.cefShell()
	if !ok {
		return &WindowStateError{Operation: action, Observed: WindowStateUnavailable,
			Cause: errors.New("CEF shell window is not attached")}
	}
	if err := host.WindowAction(action); err != nil {
		return &WindowStateError{Operation: action, Observed: WindowStateFailed, Cause: err}
	}
	observed, err := s.ReadState()
	if err != nil || observed != wanted {
		if err == nil {
			err = fmt.Errorf("CEF reported %q after %s", observed, action)
		}
		return &WindowStateError{Operation: action, Observed: observed, Cause: err}
	}
	s.logReceipt("shell.window.state", "operation", action, "observed_state", string(observed))
	return nil
}

func (s *Shell) raiseHost() (*cef.Host, error) {
	host, _, ok := s.cefShell()
	if !ok {
		return nil, errors.New("CEF shell window is not attached")
	}
	return host, nil
}

func (s *Shell) Minimize() error { return s.windowAction("minimize", WindowStateMinimized) }
func (s *Shell) Maximize() error { return s.windowAction("maximize", WindowStateMaximized) }
func (s *Shell) Restore() error  { return s.windowAction("restore", WindowStateNormal) }

// CEF's frameless drag region handles the real pointer gesture. A synthetic
// begin-move request has no CEF operation and must not claim an effect.
func (s *Shell) BeginMove() error {
	return &WindowStateError{Operation: "begin_move", Observed: WindowStateUnsupported,
		Cause: cef.ErrWindowActionUnavailable}
}

func (s *Shell) FocusCEFShell(ctx context.Context) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	host, handle, ok := s.cefShell()
	if !ok {
		return fmt.Errorf("shell: CEF shell focus unavailable before attachment")
	}
	state, err := s.ReadState()
	if err != nil {
		return fmt.Errorf("shell: CEF shell focus state: %w", err)
	}
	if state == WindowStateClosed || state == WindowStateMinimized {
		return fmt.Errorf("shell: CEF shell focus unavailable in state %q", state)
	}
	if err := host.FocusShellContext(ctx, handle); err != nil {
		return fmt.Errorf("shell: CEF shell focus request: %w", err)
	}
	// CEF has accepted the focus request; native focus readback is a separate
	// Mac witness and must not be inferred from this return value.
	s.logReceipt("shell.cef.focus.requested", "shell_handle", handle, "window_state", state)
	return nil
}

func (s *Shell) FocusAddress(ctx context.Context) error         { return s.FocusCEFShell(ctx) }
func (s *Shell) FocusInitialCEFShell(ctx context.Context) error { return s.FocusCEFShell(ctx) }

// ReadFocusSnapshot is not available on macOS; CEF accepts focus requests but
// this platform has no native focused-HWND equivalent to the Windows readback.
func (s *Shell) ReadFocusSnapshot(ctx context.Context) (FocusSnapshot, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return FocusSnapshot{}, err
	}
	return FocusSnapshot{Readback: "unsupported", Foreground: "unsupported", FocusedWindow: "unsupported",
		ContentFocused: "unsupported", ShellViewFocused: "unsupported"}, nil
}
