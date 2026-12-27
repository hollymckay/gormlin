package main

import (
	"context"
	"errors"
	"log/slog"
	"time"

	cef "github.com/jeffpierce/gormlin/internal/browser/cef"
	"github.com/jeffpierce/gormlin/internal/shell"
)

// The last safety owner for partial startup is installed before checking any
// post-allocation error. Returning an error never releases the root under CEF.
func retainWindowNativeOwner(sh *shell.Shell, log *slog.Logger) (result error) {
	host := sh.CEFHost()
	if host == nil {
		return nil
	}
	// Also covers failures before windowStartup/browser composition exists.
	// Actual native retirement alone does not join layout/adapter/log tails.
	defer func() {
		ctx, cancel := context.WithTimeout(context.Background(), windowCloseTimeout)
		defer cancel()
		result = errors.Join(result, host.RetireShellObservers(ctx), sh.Stop(ctx), host.WaitWindowlessRetired(ctx), host.WaitDispatchRetired(ctx))
	}()
	started := time.Now()
	for {
		select {
		case <-host.Retired():
			return nil
		default:
		}
		ctx, cancel := context.WithTimeout(context.Background(), windowCloseTimeout)
		err := host.Shutdown(ctx)
		cancel()
		if err == nil {
			return nil
		}
		log.Error("window native owner retained", "module", "cli", "receipt", true, "cause", err, "effect", "application_resources_retained")
		if elapsed := time.Since(started); elapsed >= quitBound {
			logEngineGivenUp(log, host.BeginShutdown("host_shutdown"), "startup-failed", errQuitTooLong, elapsed)
			if host.GiveUp() != nil {
				noteShutdownIncomplete([]string{"browser-cookies"})
			}
			return nil
		}
		time.Sleep(100 * time.Millisecond)
	}
}
func (w *windowStartup) closeNative(ctx context.Context) error {
	if w.closeWork.resumePending {
		return w.resumeNormalWork(ctx)
	}
	if w.closeWork.nativeDeclined {
		if err := w.closeWork.nativeAttempt.Reopen(ctx); err != nil {
			return err
		}
		w.closeWork.resumePending = true
		return w.resumeNormalWork(ctx)
	}
	if host := w.sh.CEFHost(); host != nil && w.closeWork.nativeAttempt == nil {
		w.closeWork.nativeAttempt = host.BeginShutdown("application_quit")
	}
	w.mu.Lock()
	w.closing = true
	w.mu.Unlock()
	w.lanes.BeginReversibleClose()
	w.gate.BeginReversibleClose()
	w.cancelNormalComposition()
	if err := w.cancelStartupWork(ctx); err != nil {
		return err
	}
	w.finalizeMu.Lock()
	w.mu.RLock()
	normal := w.normal
	w.mu.RUnlock()
	w.finalizeMu.Unlock()
	if err := w.fenceNormalWork(ctx, normal); err != nil {
		return err
	}
	var err error
	if normal != nil && normal.browser != nil && normal.browser.adapter != nil {
		err = normal.browser.Shutdown(ctx)
	} else if host := w.sh.CEFHost(); host != nil {
		err = host.Shutdown(ctx)
		if errors.Is(err, cef.ErrCloseDeclined) {
			w.closeWork.nativeDeclined = true
			if reopenErr := w.closeWork.nativeAttempt.Reopen(ctx); reopenErr != nil {
				return reopenErr
			}
		}
	}
	if errors.Is(err, cef.ErrCloseDeclined) {
		w.closeWork.resumePending = true
		return w.resumeNormalWork(ctx)
	}
	return err
}
func (w *windowStartup) shutdown() error {
	for w.quit("startup-failed") != nil {
		// Only an explicit Stay returns here, and it returns to the retained graph.
		<-w.sh.CEFHost().QuitRequests()
	}
	return w.shutdownOwners()
}
func (w *windowStartup) runWindowLifetime(requests context.Context, host *cef.Host, exitAfter int, lost, restart <-chan struct{}) (string, error) {
	// Boot owns the diagnostic deadline. Consume its request once; Stay must
	// not be followed by a second timer representing the same quit intent.
	interrupted := requests.Done()
	platform := platformQuitRequested()
	signals := bootWindowQuitRequests(requests)
	for {
		reason := "native-quit-requested"
		select {
		case <-w.sh.Done():
			reason = "shell-closed"
		case <-host.QuitRequests():
		case <-signals:
			reason = "interrupt"
		case <-restart:
			reason = "restart-requested"
		case <-platform:
		case <-interrupted:
			reason = "interrupt"
			if exitDeadlineExpired(requests, exitAfter) {
				reason = "exit-after-seconds"
			}
			interrupted = nil
		case <-lost:
			reason = "shell-renderer-unrecoverable"
			lost = nil
		}
		if w.quit(reason) == nil {
			return reason, w.shutdownOwners()
		}
		if reason == "restart-requested" {
			w.log.Info("app.restart.declined", "module", "singleinstance", "receipt", true, "cause", "page_close_declined")
			recordExitRunning() // the restart did not happen; a later crash must not read as one
		}
		w.announceShutdown(false)
	}
}
