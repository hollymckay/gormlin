//go:build windows || darwin || linux

package cef

/*
#include "shim.h"
#include "shim_hidden_capture.h"
*/
import "C"
import (
	"context"
	"errors"
	"fmt"
	"time"
)

func (h *Host) QuitRequests() <-chan struct{} { h.initLifecycle(); return h.life.quit }

// RequestQuit is every close of the window: its own button, Alt+F4, the taskbar, Cmd+Q, the tray.
func (h *Host) RequestQuit() {
	h.initLifecycle()
	if h.life.phase.Load() != 0 {
		h.quitPressedAgain()
		h.wakeLifecycle()
		return
	}
	select {
	case h.life.quit <- struct{}{}:
	default:
	}
}
func (h *Host) RetryShutdown() bool {
	h.life.mu.Lock()
	active := h.life.attempt != nil && h.life.phase.Load() != 3
	h.life.mu.Unlock()
	if active {
		h.wakeLifecycle()
	}
	return active
}

//export goCefLifecycleQuit
func goCefLifecycleQuit(epoch C.ulonglong) {
	if v, ok := nativeHosts.Load(uint64(epoch)); ok {
		v.(*Host).RequestQuit()
	}
}

//export goCefLifecycleWake
func goCefLifecycleWake(epoch C.ulonglong) {
	if v, ok := nativeHosts.Load(uint64(epoch)); ok {
		v.(*Host).wakeLifecycle()
	}
}

//export goCefLifecycleDeclined
func goCefLifecycleDeclined(epoch, attempt C.ulonglong) {
	if v, ok := nativeHosts.Load(uint64(epoch)); ok {
		h := v.(*Host)
		h.life.mu.Lock()
		a := h.life.attempt
		h.life.mu.Unlock()
		if a != nil && a.id.sequence == uint64(attempt) {
			a.state.update(func(o *ShutdownObservation) { o.Declined = true })
		}
	}
}

//export goCefLifecycleNativeEntering
func goCefLifecycleNativeEntering(epoch, attempt C.ulonglong) {
	if v, ok := nativeHosts.Load(uint64(epoch)); ok {
		h := v.(*Host)
		h.life.mu.Lock()
		a := h.life.attempt
		h.life.mu.Unlock()
		if a != nil && a.id.sequence == uint64(attempt) {
			h.life.phase.Store(2)
			a.state.update(func(o *ShutdownObservation) { o.Phase = HostNativeStarted; o.NativeCallEntered = true })
		}
	}
}

// Advance joins an already queued/entered step. Its timeout changes no native
// owner, admission fence, attempt identity, or cleanup responsibility.
func (a *ShutdownAttempt) Advance(ctx context.Context) (ShutdownObservation, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	h := a.host
	if err := h.ValidateShutdownAttempt(a); err != nil {
		o, _ := a.Observe()
		return o, err
	}
	a.stepMu.Lock()
	if a.pending != nil {
		o, _ := a.pending.Observe()
		if o.Settled {
			// PermitShell can finish native shutdown in this very step.
			// Rejoin its result once the UI thread has retired.
			if final, _ := a.Observe(); !final.NativeReturned {
				a.pending = nil
			}
		}
	}
	if a.pending == nil {
		if err := ctx.Err(); err != nil {
			a.stepMu.Unlock()
			o, _ := a.Observe()
			return o, err
		}
		a.pending = h.Dispatch(ctx, DispatchLifecycle, nil, func() error { return a.step() })
	}
	pending := a.pending
	a.stepMu.Unlock()
	_, err := pending.Wait(ctx)
	o, _ := a.Observe()
	if err != nil {
		return o, err
	}
	if o.Declined {
		return o, ErrCloseDeclined
	}
	return o, o.Error
}
func (a *ShutdownAttempt) step() error {
	h := a.host
	if C.shim_lifecycle_begin(C.uint64_t(a.id.epoch), C.uint64_t(a.id.sequence)) == 0 {
		o, _ := a.Observe()
		if o.NativeReturned {
			return nil
		}
		return errors.New("cef: shutdown admission retained blocker")
	}
	C.shim_hidden_capture_end(0) // a page lent to a screenshot closes from its own place
	h.flushProfileReleases()
	a.stepMu.Lock()
	permit := a.permitRequested
	a.stepMu.Unlock()
	if permit && C.shim_lifecycle_permit_shell(C.uint64_t(a.id.epoch), C.uint64_t(a.id.sequence)) == 0 {
		var blocked C.shim_lifecycle_snapshot_t
		C.shim_lifecycle_snapshot(&blocked)
		a.publish(blocked)
		if blocked.declined != 0 {
			return ErrCloseDeclined
		}
		return errors.New("cef: shell close still waits for native owners")
	}
	rc := int(C.shim_lifecycle_drain(C.uint64_t(a.id.sequence)))
	var s C.shim_lifecycle_snapshot_t
	C.shim_lifecycle_snapshot(&s)
	a.publish(s)
	if s.declined != 0 {
		return ErrCloseDeclined
	}
	if rc < 0 {
		return fmt.Errorf("cef: native close retained blocker %d", rc)
	}
	if s.shell_permitted == 0 || s.live != 0 || s.pending != 0 || s.windows != 0 || s.callbacks != 0 {
		return nil
	}
	if err := h.validateNativeRetirement(); err != nil {
		return err
	}
	if !drainSiteGate() {
		return nil // every held request settles on the IO thread; the next step looks again
	}
	h.pump.starve.beginTeardown("native_shutdown")
	rc = int(C.shim_shutdown_checked(C.uint64_t(a.id.epoch), C.uint64_t(a.id.sequence)))
	C.shim_lifecycle_snapshot(&s)
	a.publish(s)
	if rc < 0 {
		return fmt.Errorf("cef: native shutdown retained blocker %d", rc)
	}
	if rc == 1 {
		h.markNativeRetired()
		h.life.phase.Store(3)
		h.stopOnce.Do(func() { close(h.stopCh) })
	}
	return nil
}
func (a *ShutdownAttempt) publish(s C.shim_lifecycle_snapshot_t) {
	phase := []LifecyclePhase{HostRunning, HostClosing, HostNativeStarted, HostRetired}[int(s.phase)]
	a.host.life.phase.Store(uint32(s.phase))
	a.state.update(func(o *ShutdownObservation) {
		o.Phase = phase
		o.Declined = s.declined != 0
		o.ShellPermitted = s.shell_permitted != 0
		windowsGone := C.shim_lifecycle_window_count(1) == 0
		o.NonShellClosed = s.non_shell == 0 && windowsGone
		o.VisibleClosed = s.visible == 0 && windowsGone
		o.NativeCallEntered = s.native_called != 0
		o.NativeReturned = s.phase == 3
		o.PendingCreations = uint32(s.pending)
		o.LiveBrowsers = uint32(s.live)
		o.NativeWindows = uint32(s.windows)
		o.WaitingBrowserID = int(s.waiting_browser_id)
		o.WaitingHandle = int(s.waiting_handle)
		o.WaitingKind = int(s.waiting_kind)
		o.WaitingClosing = s.waiting_closing != 0
	})
}
func (a *ShutdownAttempt) PermitShell(ctx context.Context) (ShutdownObservation, error) {
	o, _ := a.Observe()
	if !o.NonShellClosed {
		return o, errors.New("cef: non-shell owners remain")
	}
	a.stepMu.Lock()
	a.permitRequested = true
	a.stepMu.Unlock()
	return a.Advance(ctx)
}
func (a *ShutdownAttempt) Reopen(ctx context.Context) error {
	h := a.host
	a.stepMu.Lock()
	if a.reopen != nil {
		o, _ := a.reopen.Observe()
		if o.Settled && o.Error != nil && !o.EffectStarted {
			a.reopen = nil
		}
	}
	if a.reopen == nil {
		a.reopen = h.Dispatch(ctx, DispatchLifecycle, func() error { return h.ValidateShutdownAttempt(a) }, func() error {
			if C.shim_lifecycle_reopen(C.uint64_t(a.id.epoch), C.uint64_t(a.id.sequence)) == 0 {
				return errors.New("cef: shutdown cannot reopen without matching Stay")
			}
			h.life.mu.Lock()
			h.life.attempt = nil
			h.life.phase.Store(0)
			h.life.mu.Unlock()
			h.reopenPlatformAdmission()
			return nil
		})
	}
	t := a.reopen
	a.stepMu.Unlock()
	_, err := t.Wait(ctx)
	return err
}
func (h *Host) Shutdown(ctx context.Context) error {
	if h == nil {
		return ErrHostClosed
	}
	if ctx == nil {
		ctx = context.Background()
	}
	select {
	case <-h.doneCh:
		return nil
	default:
	}
	a := h.BeginShutdown("host_shutdown")
	for {
		o, err := a.Advance(ctx)
		if err != nil {
			return err
		}
		if o.NativeReturned {
			select {
			case <-h.doneCh:
				clearActiveHost(h)
				retireHostShellBinding(h)
				return nil
			case <-ctx.Done():
				return ctx.Err()
			}
		}
		if o.NonShellClosed && !o.ShellPermitted {
			if _, err = a.PermitShell(ctx); err != nil {
				return err
			}
			continue
		}
		_, changed := a.Observe()
		select {
		case <-changed:
		case <-time.After(50 * time.Millisecond):
		case <-ctx.Done():
			return ctx.Err()
		case <-h.doneCh:
			return nil
		}
	}
}
