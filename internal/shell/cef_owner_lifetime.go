//go:build windows || darwin || linux

package shell

import (
	"context"
	"errors"

	cef "github.com/jeffpierce/gormlin/internal/browser/cef"
)

func (s *Shell) CEFHost() *cef.Host {
	if s == nil {
		return nil
	}
	return s.cefOwner.Load()
}

// Close is the window's own close button and the tray's Quit: it asks the application to quit, as Alt+F4 does, and
// does not wait for it. While the quit is under way it is a further press (cef.Host.RequestQuit), never an error.
func (s *Shell) Close() error {
	host := s.CEFHost()
	if host == nil {
		return &WindowStateError{Operation: "close", Observed: WindowStateUnavailable, Cause: errors.New("CEF shell window is not attached")}
	}
	host.RequestQuit()
	s.logReceipt("shell.window.close_requested")
	return nil
}
func (s *Shell) watchCEFWindow(host *cef.Host) {
	// WindowClosed alone is not native retirement and never unwinds the host.
	<-host.Retired()
	s.stopTray()
	s.RetireCEFPageChannel()
	waitWindowLayoutObserver(s.layoutDone)
	s.doneOnce.Do(func() { close(s.done) })
}
func (s *Shell) ShutdownCEFChild(ctx context.Context) error {
	if s == nil {
		return nil
	}
	host := s.CEFHost()
	if host == nil {
		return nil
	}
	if err := host.Shutdown(ctx); err != nil {
		return err
	}
	s.RetireCEFPageChannel()
	s.stopTray()
	select {
	case <-s.done:
		return s.Err()
	case <-ctx.Done():
		return ctx.Err()
	}
}
func (s *Shell) Stop(ctx context.Context) error { return s.ShutdownCEFChild(ctx) }
