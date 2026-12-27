//go:build windows || darwin || linux

package cef

import (
	"context"
	"time"
)

func (t *WindowlessCreationTicket) retireWindowless(closed bool) {
	t.state.update(func(o *WindowlessCreationObservation) {
		o.Ready, o.Closed, o.Terminal = false, closed, true
	})
	o, _ := t.Observe()
	if o.Session != nil {
		o.Session.retireWindowless()
	}
	if t.host != nil {
		t.host.log.Info("cef.fetch.retired", "module", moduleBrowser, "receipt", true,
			"browser_key", o.Key.String(), "created", o.Created, "closed", closed, "cause", o.Error)
	}
	close(t.retired)
}

// This owner lives until exact native retirement, not a caller's wait deadline.
// It retries only definite no-start cleanup; an issued close is observed once.
func (t *WindowlessCreationTicket) retainWindowless() {
	defer t.releaseWindowlessOwner()
	dispatch, err := t.dispatch.Wait(context.Background())
	t.state.update(func(o *WindowlessCreationObservation) {
		o.Settled = true
		o.Error, o.EffectStarted = err, dispatch.EffectStarted
		if !dispatch.EffectStarted {
			o.Terminal = true
		}
	})
	o, _ := t.Observe()
	if o.Terminal {
		t.retireWindowless(false)
		return
	}
	var cleanup *CloseTicket
	var retryClose, waitLogged bool
	for {
		t.host.life.mu.Lock()
		native := t.host.life.creations[o.Key]
		changed := t.host.life.changed
		t.host.life.mu.Unlock()
		if native.Closed {
			t.state.update(func(o *WindowlessCreationObservation) { o.Created = native.Created })
			t.retireWindowless(true)
			return
		}
		abandoned := err != nil
		abandonWake := t.abandoned
		select {
		case <-t.abandoned:
			abandoned = true
		default:
		}
		if abandoned {
			abandonWake = nil
		}
		if native.Created && !o.Created {
			t.state.update(func(o *WindowlessCreationObservation) {
				o.Created = true
				o.Ready = err == nil && o.Session != nil && !abandoned
			})
			o, _ = t.Observe()
		}
		if abandoned {
			t.state.update(func(o *WindowlessCreationObservation) { o.Ready = false })
		}
		if abandoned && native.Created && cleanup == nil {
			cleanup = t.host.CloseBrowser(context.Background(), o.Key, CleanupUnpresented)
			t.state.update(func(o *WindowlessCreationObservation) { o.Close = cleanup })
		}
		var closeWake <-chan struct{}
		if cleanup != nil {
			c, wake := cleanup.Observe()
			closeWake = wake
			retryClose = c.Error != nil && !c.EffectStarted && !c.Declined && !c.Closed
			if retryClose && !waitLogged {
				waitLogged = true
				t.host.log.Info("cef.fetch.close_waits", "module", moduleBrowser, "receipt", true, "browser_key", o.Key.String(),
					"cause", c.Error.Error(), "next", "asked again every 100 ms")
			}
		}
		var poll <-chan time.Time
		var timer *time.Timer
		if !native.Created || retryClose {
			timer = time.NewTimer(100 * time.Millisecond)
			poll = timer.C
		}
		select {
		case <-changed:
		case <-abandonWake:
		case <-closeWake:
		case <-poll:
			if retryClose {
				cleanup, retryClose = nil, false
			}
			if !native.Created {
				t.collectWindowless()
			}
		case <-t.host.doneCh:
			// Host retirement includes the native census. It cannot be inferred
			// from Close returning, the shell closing, or a failed waiter.
			t.retireWindowless(true)
			if timer != nil {
				timer.Stop()
			}
			return
		}
		if timer != nil {
			timer.Stop()
		}
	}
}

func (t *WindowlessCreationTicket) releaseWindowlessOwner() {
	if t.host == nil {
		return
	}
	t.host.life.mu.Lock()
	delete(t.host.life.windowless, t)
	t.host.life.mu.Unlock()
	t.host.wakeLifecycle()
}

// WaitWindowlessRetired joins Go result/cleanup owners after native retirement
// and the caller's ordinary producers have joined. It does not initiate quit.
func (h *Host) WaitWindowlessRetired(ctx context.Context) error {
	if h == nil {
		return nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	h.initLifecycle()
	for {
		h.life.mu.Lock()
		pending, changed := len(h.life.windowless), h.life.changed
		h.life.mu.Unlock()
		if pending == 0 {
			return nil
		}
		select {
		case <-changed:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}
