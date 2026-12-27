//go:build windows || darwin || linux

package cef

/*
#include "shim.h"
#include "shim_lifecycle.h"
*/
import "C"
import (
	"context"
	"sync/atomic"
	"time"
)

var engineGivenUp atomic.Bool

// GiveUp ends this host without cef_shutdown, which waits for every browser: one of them does not close. The window
// leaves the screen, the engine gets no more work, and the host counts as retired, so that every owner waiting for
// the engine goes on, saves and ends. The process then has to end in EndProcess.
func (h *Host) GiveUp() {
	ctx, cancel := context.WithTimeout(context.Background(), time.Second) // the engine's thread may be the one that is stuck
	defer cancel()
	_, err := h.Dispatch(ctx, DispatchLifecycle, nil, func() error { C.shim_lifecycle_give_up(); return nil }).Wait(ctx)
	if err != nil {
		h.log.Warn("cef.give_up.window_not_hidden", "module", moduleBrowser, "receipt", true, "cause", err.Error(),
			"effect", "the window stays on the screen until the process ends; cookies of the last 30 s may be missing")
	}
	engineGivenUp.Store(true)
	h.stopOnce.Do(func() { close(h.stopCh) })
	h.closeDispatch()
	h.windowClosingOnce.Do(func() { close(h.windowClosing) })
	h.windowClosedOnce.Do(func() { close(h.windowClosed) })
}

// EndProcess ends the process here and now when the engine was given up: a return through main, and on Windows the end
// of the engine's own thread, would run the engine's teardown under its live browsers. Otherwise it returns code.
func EndProcess(code int) int {
	if engineGivenUp.Load() {
		exitNow(code)
	}
	return code
}

// pressGap tells two presses of the close button apart. A held Alt+F4 repeats faster, and so does a double click.
const pressGap = 300 * time.Millisecond

// quitPressedAgain counts the person's close presses since the quit began: the first is accepted, the second ends the wait.
func (h *Host) quitPressedAgain() {
	h.life.mu.Lock()
	a, now := h.life.attempt, time.Now()
	again := a != nil && a.presses < 2 && now.Sub(h.life.lastPress) >= pressGap
	h.life.lastPress = now
	decision := "already_closing"
	if again {
		a.presses++
		if a.presses == 2 {
			decision = "end_now"
			close(a.insisted)
		}
	}
	h.life.mu.Unlock()
	if again {
		h.log.Info("cef.quit.pressed_again", "module", moduleBrowser, "receipt", true, "attempt", a.id.String(), "decision", decision)
	}
}

// Insisted is closed when the person has pressed close twice more while this quit was under way.
func (a *ShutdownAttempt) Insisted() <-chan struct{} { return a.insisted }

// LeaveQuestionOpen reports a page that asks the person Leave or Stay and waits for the answer.
func (h *Host) LeaveQuestionOpen() bool {
	dialogs, _ := h.ObserveJSDialogs()
	for _, d := range dialogs {
		if d.JSDialog.Kind == JSDialogBeforeUnload {
			return true
		}
	}
	return false
}
