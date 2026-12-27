//go:build windows || darwin || linux

package cef

/*
#include "shim.h"
*/
import "C"
import (
	"context"
	"errors"
	"fmt"
)

// errPageStillLoading: the page was told to stop loading and is asked to close once it has. Nothing was asked yet.
var errPageStillLoading = errors.New("cef: the hidden page is still loading; it closes once it has stopped")

type CloseObservation struct {
	Key                                        BrowserKey
	Purpose                                    ClosePurpose
	Attempt                                    uint64
	Requested, Closed, Declined, EffectStarted bool
	Error                                      error
}

// CloseTicket is the outcome of one native close. The host keeps it for as
// long as it runs, so it must not hold the dispatch that made it: that keeps
// the caller's context, which for an agent's close is its whole tool call.
type CloseTicket struct {
	host  *Host
	state retainedObservation[CloseObservation]
}

func (h *Host) Close(ctx context.Context, handle Handle) error {
	key, ok := h.BrowserKey(handle)
	if !ok {
		return ErrCloseTargetGone
	}
	_, err := h.CloseBrowser(ctx, key, CloseVisible).Wait(ctx)
	return err
}
func (t *CloseTicket) Observe() (CloseObservation, <-chan struct{}) { return t.state.observe() }
func (t *CloseTicket) Wait(ctx context.Context) (CloseObservation, error) {
	o, err := waitObservation(ctx, &t.state, func(o CloseObservation) bool { return o.Closed || o.Declined || o.Error != nil })
	if err != nil {
		return o, err
	}
	if o.Declined {
		return o, ErrCloseDeclined
	}
	return o, o.Error
}
func (h *Host) CloseBrowser(ctx context.Context, key BrowserKey, purpose ClosePurpose) *CloseTicket {
	h.initLifecycle()
	h.life.mu.Lock()
	if old := h.life.closes[key]; old != nil {
		o, _ := old.Observe()
		if !o.Declined && (o.Error == nil || o.EffectStarted) {
			h.life.mu.Unlock()
			return old
		}
	}
	h.life.sequence++
	attempt := h.life.sequence
	if a := h.life.attempt; a != nil {
		attempt = a.id.sequence
	}
	t := &CloseTicket{host: h}
	t.state.value = CloseObservation{Key: key, Purpose: purpose, Attempt: attempt}
	if key.epoch != h.life.epoch || !key.Valid() {
		t.state.value.Error = ErrCloseTargetGone
		h.life.mu.Unlock()
		return t
	}
	if h.life.closed[key] {
		t.state.value.Closed = true
		h.life.mu.Unlock()
		return t
	}
	h.life.closes[key] = t
	h.life.mu.Unlock()
	dispatch := h.Dispatch(ctx, DispatchLifecycle, nil, func() error {
		cleanup := 0
		if purpose == CleanupUnpresented {
			cleanup = 1
		}
		rc := int(C.shim_lifecycle_close(C.uint64_t(key.token), C.uint64_t(attempt), C.int(cleanup)))
		var err error
		if rc == C.SHIM_LIFECYCLE_CLOSE_LATER {
			err = errPageStillLoading
		}
		if rc < 0 {
			err = fmt.Errorf("cef: native close retained blocker %d", rc)
		}
		if rc == 0 {
			err = ErrCloseTargetGone
		}
		t.state.update(func(o *CloseObservation) {
			if o.Closed || o.Declined {
				return
			}
			o.Requested = err == nil
			o.EffectStarted = err == nil
			o.Error = err
		})
		return err
	})
	// A retained dispatch watcher belongs to this Host ticket, not the caller's
	// deadline. It only publishes settlement and never retries a native effect.
	go func() {
		o, err := dispatch.Wait(context.Background())
		if err != nil {
			t.state.update(func(c *CloseObservation) {
				// A native refusal already published its precise no-close result. Do not
				// replace it with the broader fact that the dispatch function was entered.
				if !c.Closed && !c.Declined && c.Error == nil {
					c.Error = err
					c.EffectStarted = o.EffectStarted
				}
			})
		}
	}()
	return t
}

//export goCefLifecycleBrowser
func goCefLifecycleBrowser(epoch, key C.ulonglong, handle, browserID, kind, openerID C.int, profile, attempt C.ulonglong, state C.int) {
	owner, ok := nativeHosts.Load(uint64(epoch))
	if !ok {
		return
	}
	h := owner.(*Host)
	h.initLifecycle()
	if uint64(epoch) != h.life.epoch {
		return
	}
	k := BrowserKey{uint64(epoch), uint64(key), Handle(handle)}
	trackSiteTarget(k, int(browserID), int(openerID), int(state))
	h.life.mu.Lock()
	if state == 0 || state == 1 {
		h.life.nativeProfiles[k.token] = uint64(profile)
	}
	if state == 2 {
		delete(h.life.nativeProfiles, k.token)
	}
	if handle > 0 {
		created := h.life.creations[k]
		created.Key = k
		created.Handle = Handle(handle)
		if state == 1 {
			created.Created = true
		}
		if state == 2 {
			created.Closed = true
		}
		h.life.creations[k] = created
	}
	if state == 1 && handle > 0 {
		h.life.browsers[Handle(handle)] = k
	}
	if state == 2 {
		h.life.closed[k] = true
		if current := h.life.browsers[Handle(handle)]; current == k {
			delete(h.life.browsers, Handle(handle))
		}
	}
	t := h.life.closes[k]
	h.life.mu.Unlock()
	if state == 2 && browserID > 0 {
		h.secureCaptureGate().ForgetPopup(int(browserID)) // nothing kept unless it was a secure popup
	}
	if t != nil {
		t.state.update(func(o *CloseObservation) {
			if state == 2 {
				o.Closed = true
				o.Error = nil
			}
			if state == 3 && uint64(attempt) == o.Attempt && !o.Closed {
				o.Declined = true
				o.Error = ErrCloseDeclined
			}
		})
	}
	h.wakeLifecycle()
}
