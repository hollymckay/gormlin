package main

import (
	"context"
	"errors"
	"log/slog"
	"time"

	cef "github.com/jeffpierce/gormlin/internal/browser/cef"
)

// How long a quit may take. The time in which a page asks the person Leave or Stay is not counted.
const (
	// hiddenBrowserBound counts from the quit request and applies once every tab and popup is closed and the browser
	// session is saved: a hidden browser (an agent's page fetch or headless browsing) then holds nothing of the person's.
	hiddenBrowserBound = 5 * time.Second
	// quitBound is for everything else a quit waits for, the save of the browser session included. A restarted Gormlin
	// waits takeoverWaitBudget for this one: the owners' shutdown after this bound fits into that too.
	quitBound = 15 * time.Second
	// quitTry is how often a quit that waits says for what. Longer than hiddenBrowserBound, which has its own line.
	quitTry = hiddenBrowserBound + time.Second
	// lastSaveBound is for a session that was not saved yet when the engine is given up.
	lastSaveBound = 2 * time.Second
	// processEndBound is for all that follows once the engine is down or given up, whichever wait it is that hangs.
	processEndBound = 150 * time.Second
)

var (
	errHiddenBrowserHeld = errors.New("a hidden browser did not close")
	errQuitTooLong       = errors.New("the quit did not finish in time")
	errQuitPressedAgain  = errors.New("close was pressed again")
)

// quit runs one quit to its end: nil when the engine is down, or was given up because a bound was reached or the person
// pressed close again; cef.ErrCloseDeclined when the person chose Stay.
func (w *windowStartup) quit(reason string) error {
	w.announceShutdown(true)
	started := time.Now()
	limit, end := context.WithCancelCause(context.Background())
	defer end(nil)
	host := w.sh.CEFHost()
	if host != nil {
		go w.limitQuit(limit, end, host, host.BeginShutdown("application_quit"), started)
	}
	for try := 1; ; try++ {
		ctx, cancel := context.WithTimeout(limit, quitTry)
		err := w.closeNativeWithin(ctx, limit)
		cancel()
		elapsed := time.Since(started)
		switch {
		case err == nil:
			w.log.Info("app.quit.native_closed", "module", "cli", "receipt", true, "reason", reason, "tries", try, "elapsed_ms", elapsed.Milliseconds())
			limitProcessEnd(w.log)
			return nil
		case errors.Is(err, cef.ErrCloseDeclined):
			return err
		case limit.Err() != nil:
			w.giveUpEngine(host, reason, context.Cause(limit), elapsed)
			limitProcessEnd(w.log)
			return nil
		}
		// The owner that held the close logs its own line (browser close still
		// waiting); this one counts the tries whichever step returned.
		w.log.Warn("app.quit.still_closing", "module", "cli", "receipt", true, "reason", reason, "try", try,
			"elapsed_ms", elapsed.Milliseconds(), "cause", err.Error(), "effect", "application still open; the close is tried again")
		time.Sleep(100 * time.Millisecond)
	}
}

// limitProcessEnd ends a process that still runs processEndBound from now. It writes no exit marker.
func limitProcessEnd(log *slog.Logger) {
	time.AfterFunc(processEndBound, func() {
		// On its own: the log may be the wait that hangs. The file gets a second to take the line.
		go log.Error("app.quit.process_ended_late", "module", "cli", "receipt", true, "bound_ms", processEndBound.Milliseconds(),
			"cause", "a wait after the browser engine's end did not finish", "effect", "the process ends now; the next start settles what was left")
		time.Sleep(time.Second)
		cef.ExitNow(exitFailure)
	})
}

// closeNativeWithin leaves a step behind that is stuck in the engine and does not give way when the quit's time is over.
func (w *windowStartup) closeNativeWithin(ctx, limit context.Context) error {
	done := make(chan error, 1)
	go func() { done <- w.closeNative(ctx) }()
	select {
	case err := <-done:
		return err
	case <-limit.Done():
	}
	select {
	case err := <-done:
		return err
	case <-time.After(time.Second):
		return limit.Err()
	}
}

// limitQuit ends the quit's context when one of its bounds is reached or the person insists.
func (w *windowStartup) limitQuit(ctx context.Context, end context.CancelCauseFunc, host *cef.Host, attempt *cef.ShutdownAttempt, started time.Time) {
	counted := started
	tick := time.NewTicker(100 * time.Millisecond)
	defer tick.Stop()
	defer w.d.instance.SetLeaveQuestionOpen(false)
	for {
		select {
		case <-ctx.Done():
			return
		case <-attempt.Insisted():
			end(errQuitPressedAgain)
			return
		case <-tick.C:
		}
		asked := host.LeaveQuestionOpen()
		w.d.instance.SetLeaveQuestionOpen(asked) // a new Gormlin that waits for this one does not count this time either
		if asked {
			counted = time.Now()
			continue
		}
		o, _ := attempt.Observe()
		if time.Since(started) >= hiddenBrowserBound && o.VisibleClosed && !o.NonShellClosed && w.browserSessionSaved() {
			end(errHiddenBrowserHeld)
			return
		}
		if time.Since(counted) >= quitBound {
			end(errQuitTooLong)
			return
		}
	}
}

// browserSessionSaved reports that this quit's browser session is on disk.
func (w *windowStartup) browserSessionSaved() bool {
	w.mu.RLock()
	defer w.mu.RUnlock()
	return w.normal != nil && w.normal.browser != nil && w.normal.browser.closeSaved()
}

// giveUpEngine ends the wait for the browser engine. It saves the browser session if that was still open; the callers
// then stop their owners as after an ordinary close, and boot writes the exit marker and ends the process.
func (w *windowStartup) giveUpEngine(host *cef.Host, reason string, cause error, elapsed time.Duration) {
	attempt := host.BeginShutdown("application_quit") // the one that did not finish
	var saveErr error
	w.mu.RLock()
	normal := w.normal
	w.mu.RUnlock()
	if normal != nil && normal.browser != nil {
		if saveErr = normal.browser.saveSessionNow(attempt); saveErr != nil {
			noteShutdownIncomplete([]string{"browser-session-save"})
		}
	}
	logEngineGivenUp(w.log, attempt, reason, cause, elapsed, "session_saved", saveErr == nil, "session_error", errorText(saveErr))
	if host.GiveUp() != nil {
		noteShutdownIncomplete([]string{"browser-cookies"})
	}
}

func logEngineGivenUp(log *slog.Logger, attempt *cef.ShutdownAttempt, reason string, cause error, elapsed time.Duration, more ...any) {
	o, _ := attempt.Observe()
	waitingOn, browser := waitingBrowser(o)
	args := append([]any{"module", "cli", "receipt", true, "reason", reason, "cause", cause.Error(), "elapsed_ms", elapsed.Milliseconds(),
		"hidden_browser_bound_ms", hiddenBrowserBound.Milliseconds(), "quit_bound_ms", quitBound.Milliseconds(), "waiting_on", waitingOn}, browser...)
	log.Warn("app.quit.engine_given_up", append(append(args, more...),
		"effect", "the data owners are stopped and saved as in every quit, then the process ends without the browser engine's own shutdown, which releases the profile")...)
}
