//go:build windows || darwin || linux

package cef

/*
#include "shim.h"
#include "shim_lifecycle.h"
*/
import "C"
import (
	"context"
	"errors"
	"sync/atomic"
	"time"
)

var engineGivenUp atomic.Bool

// EngineGivenUp: the browser engine lives until this process ends, so what it uses must not be handed on before that.
func EngineGivenUp() bool { return engineGivenUp.Load() }

var cookiesWritten = make(chan struct{}, 1)

//export goCefCookiesWritten
func goCefCookiesWritten() { cookiesWritten <- struct{}{} }

// GiveUp ends this host without cef_shutdown, which waits for every browser: one of them does not close. The window
// leaves the screen, the engine gets no more work, and the host counts as retired, so that every owner waiting for
// the engine goes on, saves and ends. The process then has to end in EndProcess. An error says that the cookies of the
// last 30 s, a new sign-in among them, may not be on disk.
func (h *Host) GiveUp() error {
	started := time.Now()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second) // the engine's thread may be the one that is stuck
	defer cancel()
	asked := false
	_, err := h.Dispatch(ctx, DispatchLifecycle, nil, func() error { asked = C.shim_lifecycle_give_up() != 0; return nil }).Wait(ctx)
	windowHidden := err == nil
	if err == nil && !asked {
		err = errors.New("cef: the cookie store cannot be reached")
	} else if err == nil {
		// The engine's thread runs its work until stopCh closes below, so the answer can arrive.
		select {
		case <-cookiesWritten:
		case <-ctx.Done():
			err = errors.New("cef: the cookie store did not answer in time")
		}
	}
	if err != nil {
		h.log.Warn("cef.give_up.cookies_not_saved", "module", moduleBrowser, "receipt", true, "cause", err.Error(), "window_hidden", windowHidden,
			"elapsed_ms", time.Since(started).Milliseconds(), "effect", "cookies of the last 30 s may be missing; a window not hidden stays until the process ends")
	} else {
		h.log.Info("cef.give_up.cookies_saved", "module", moduleBrowser, "receipt", true, "elapsed_ms", time.Since(started).Milliseconds())
	}
	engineGivenUp.Store(true)
	h.stopOnce.Do(func() { close(h.stopCh) })
	h.closeDispatch()
	h.windowClosingOnce.Do(func() { close(h.windowClosing) })
	h.windowClosedOnce.Do(func() { close(h.windowClosed) })
	return err
}

// EndProcess ends the process here and now when the engine was given up: a return through main, and on Windows the end
// of the engine's own thread, would run the engine's teardown under its live browsers. Otherwise it returns code.
func EndProcess(code int) int {
	if engineGivenUp.Load() {
		ExitNow(code)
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
