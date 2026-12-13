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
	"runtime"
)

func (h *Host) createWindowless(ctx context.Context, url, language string, agent bool) *WindowlessCreationTicket {
	if h != nil {
		h.initLifecycle()
	}
	t := &WindowlessCreationTicket{host: h, abandoned: make(chan struct{}), retired: make(chan struct{})}
	if h != nil {
		h.life.mu.Lock()
		h.life.windowless[t] = struct{}{}
		h.life.mu.Unlock()
		h.wakeLifecycle()
	}
	guard := func() error {
		if err := checkInputGuard(ctx); err != nil {
			return err
		}
		select {
		case <-t.abandoned:
			return beforeStartError(context.Canceled)
		default:
			return nil
		}
	}
	t.dispatch = h.Dispatch(ctx, DispatchContent, guard, func() error {
		u := utf16Units(url)
		var lang []uint16
		if !agent {
			lang = utf16Units(language)
		}
		C.shim_lifecycle_capture_creation_begin()
		var handle C.int
		if agent {
			handle = C.shim_create_agent_browser(u16ptr(u), C.int(len(u)))
		} else {
			handle = C.shim_create_fetch_browser(u16ptr(u), C.int(len(u)), u16ptr(lang), C.int(len(lang)))
		}
		runtime.KeepAlive(u)
		runtime.KeepAlive(lang)
		var reserved C.int
		token := uint64(C.shim_lifecycle_capture_creation_end(&reserved))
		key := BrowserKey{}
		if token != 0 {
			key = BrowserKey{h.life.epoch, token, Handle(reserved)}
		}
		t.state.update(func(o *WindowlessCreationObservation) {
			o.Key, o.EffectStarted = key, true
			// No reservation proves no browser owner, even if context setup ran.
			o.Terminal = token == 0
		})
		if handle == 0 {
			return fmt.Errorf("cef: windowless creation failed or retained: cause=%s", C.GoString(C.shim_creation_error()))
		}
		if !key.Valid() || key.handle != Handle(handle) {
			// A missing identity after reported creation cannot prove retirement.
			t.state.update(func(o *WindowlessCreationObservation) { o.Terminal = false })
			return errors.New("cef: windowless browser has no matching retained native identity")
		}
		s := &FetchSession{host: h, handle: Handle(handle), key: key, events: make(chan Event, fetchEventBuffer), owner: t}
		fetchRegistry.mu.Lock()
		fetchRegistry.sessions[s.handle] = s
		fetchRegistry.mu.Unlock()
		t.state.update(func(o *WindowlessCreationObservation) { o.Session = s })
		h.log.Info("cef.fetch.created", "module", moduleBrowser, "handle", s.handle, "browser_key", key.String(), "agent", agent, "language", fetchLanguageForLog(language))
		return nil
	})
	go t.retainWindowless()
	return t
}

// Collection only consumes final envelope witnesses; it never replays create.
func (t *WindowlessCreationTicket) collectWindowless() {
	_, _ = t.host.Dispatch(context.Background(), DispatchLifecycle, nil, func() error {
		C.shim_lifecycle_collect()
		return nil
	}).Wait(context.Background())
}
