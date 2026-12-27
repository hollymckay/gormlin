package main

// windowcontrol.go adapts the shell's CEF Views window-state API to the bridge
// so internal/bridge never imports internal/shell just to spell the verbs.
// Kept out of window.go to stay under that file's 300-line house limit
// (browserwiring.go's autorunQuery split for the same reason).

import (
	"fmt"

	"github.com/jeffpierce/gormlin/internal/alerts"
	"github.com/jeffpierce/gormlin/internal/bridge"
	"github.com/jeffpierce/gormlin/internal/shell"
)

// shellActivationFocus is the one path that brings the running window forward:
// a second launch, a notification click and a link opened from another app
// (activation.go, activation_open_url.go). Raise keeps the window's size state;
// a maximized or full-screen window stays so. Its state is read back after the
// action, including when the action itself failed.
func shellActivationFocus(sh *shell.Shell) alerts.WindowFocus {
	return func() (string, error) {
		raiseErr := sh.Raise()
		observed, readErr := sh.ReadState()
		if raiseErr != nil {
			return string(observed), raiseErr
		}
		if readErr != nil {
			return string(observed), fmt.Errorf("windowcontrol: activation focus readback failed: %w", readErr)
		}
		return string(observed), nil
	}
}

// windowControlHandler closes over sh and returns the bridge.Deps callback.
// Each verb is followed by a fresh CEF window-state readback. The observed
// state never comes from the action's requested value.
func windowControlHandler(sh *shell.Shell) bridge.WindowControlHandler {
	return func(wireAction string) (string, error) {
		action := bridge.WindowControlAction(wireAction)
		if action == bridge.WindowActionReadState {
			observed, err := sh.ReadState()
			return string(observed), err
		}
		var actionErr error
		switch action {
		case bridge.WindowActionMinimize:
			actionErr = sh.Minimize()
		case bridge.WindowActionMaximize:
			actionErr = sh.Maximize()
		case bridge.WindowActionRestore:
			actionErr = sh.Restore()
		case bridge.WindowActionClose:
			actionErr = sh.Close()
		case bridge.WindowActionBeginMove:
			// Retained for callers of the old verb. CEF drag regions now own
			// movement; the shell returns a typed unavailable result here.
			actionErr = sh.BeginMove()
		default:
			// routeWindowControl already rejects unknown actions before the
			// handler is ever called; this is defense-in-depth, not a
			// reachable path in the shipped wiring.
			return "", fmt.Errorf("windowcontrol: unknown action %q", action)
		}

		observed, readErr := sh.ReadState()
		if action == bridge.WindowActionClose && actionErr == nil {
			return string(observed), nil // the quit it asked for may have taken the window already
		}
		if actionErr != nil {
			return string(observed), actionErr
		}
		if readErr != nil {
			return string(observed), fmt.Errorf("windowcontrol: %s succeeded but readback failed: %w", action, readErr)
		}
		return string(observed), nil
	}
}
