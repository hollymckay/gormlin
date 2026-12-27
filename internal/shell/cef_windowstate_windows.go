//go:build windows

package shell

import (
	"fmt"
	"time"

	cef "github.com/jeffpierce/gormlin/internal/browser/cef"
)

func (s *Shell) cefViewsHost() (*cef.Host, error) {
	attachMu.Lock()
	a := attachment
	attachMu.Unlock()
	if a == nil || a.shell != s || a.shellHandle == 0 {
		return nil, errWindowStateGone
	}
	return a.host, nil
}

func (s *Shell) raiseHost() (*cef.Host, error) { return s.cefViewsHost() }

func cefViewsState(value cef.WindowState) WindowState {
	switch {
	case !value.Present || value.Closed:
		return WindowStateClosed
	case value.Minimized:
		return WindowStateMinimized
	case value.Maximized:
		return WindowStateMaximized
	default:
		return WindowStateNormal
	}
}

func (s *Shell) readCEFViewsWindowState() (WindowState, error) {
	select {
	case <-s.done:
		return WindowStateClosed, s.Err()
	default:
	}
	host, err := s.cefViewsHost()
	if err != nil {
		return WindowStateClosed, &WindowStateError{Operation: "read_state",
			Observed: WindowStateClosed, Cause: err}
	}
	value, err := host.WindowState()
	if err != nil {
		return WindowStateFailed, &WindowStateError{Operation: "read_state",
			Observed: WindowStateFailed, Cause: err}
	}
	observed := cefViewsState(value)
	logWindowStateReceipt(s, "read_state", observed, nil)
	return observed, nil
}

func (s *Shell) cefViewsWindowAction(action string, wanted WindowState) error {
	host, err := s.cefViewsHost()
	if err != nil {
		return s.cefViewsActionError(action, WindowStateClosed, err)
	}
	if err := host.WindowAction(action); err != nil {
		return s.cefViewsActionError(action, WindowStateFailed, err)
	}
	deadline := time.Now().Add(500 * time.Millisecond)
	for {
		value, readErr := host.WindowState()
		if readErr != nil {
			return s.cefViewsActionError(action, WindowStateFailed, readErr)
		}
		observed := cefViewsState(value)
		if observed == wanted {
			logWindowStateReceipt(s, action, observed, nil)
			return nil
		}
		if time.Now().After(deadline) {
			return s.cefViewsActionError(action, observed,
				fmt.Errorf("CEF reported %q after %s", observed, action))
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func (s *Shell) cefViewsActionError(action string, observed WindowState, cause error) error {
	err := &WindowStateError{Operation: action, Observed: observed, Cause: cause}
	logWindowStateReceipt(s, action, observed, err)
	return err
}
