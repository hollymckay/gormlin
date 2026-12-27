//go:build windows || darwin || linux

package cef

/*
#include "shim.h"
int shim_create_agent_sibling(int parent, unsigned long long parent_token,
                              const unsigned short* url, int url_len);
int shim_agent_sibling_parent_ok(int handle, unsigned long long token);
*/
import "C"
import (
	"context"
	"errors"
	"fmt"
	"runtime"
)

func (h *Host) createWindowless(ctx context.Context, url string, agent bool) *WindowlessCreationTicket {
	return h.createWindowlessFrom(ctx, url, agent, nil)
}

// createWindowlessFrom creates a first page when parent is nil, else an agent
// sibling in parent's actual request context. The parent's exact native
// incarnation is checked on the UI thread before any context is acquired.
func (h *Host) createWindowlessFrom(ctx context.Context, url string, agent bool, parent *AgentSession) *WindowlessCreationTicket {
	if h != nil {
		h.initLifecycle()
	}
	t := &WindowlessCreationTicket{host: h, agent: agent, abandoned: make(chan struct{}), retired: make(chan struct{})}
	if h != nil {
		h.life.mu.Lock()
		h.life.windowless[t] = struct{}{}
		h.life.mu.Unlock()
		h.wakeLifecycle()
	}
	var parentKey BrowserKey
	guard := func() error {
		if err := checkInputGuard(ctx); err != nil {
			return err
		}
		select {
		case <-t.abandoned:
			return beforeStartError(context.Canceled)
		default:
		}
		if parent == nil {
			return nil
		}
		key, err := h.siblingParent(parent)
		if err != nil {
			return err
		}
		if C.shim_agent_sibling_parent_ok(C.int(key.handle), C.ulonglong(key.token)) == 0 {
			return siblingRefusal("its native page is closing or retired")
		}
		parentKey = key
		return nil
	}
	t.dispatch = h.Dispatch(ctx, DispatchContent, guard, func() error {
		u := utf16Units(url)
		var registered *FetchSession
		h.beginCreationMetadata()
		defer func() {
			if registered == nil {
				h.endCreationMetadata(nil)
			}
		}()
		C.shim_lifecycle_capture_creation_begin()
		var handle C.int
		switch {
		case parent != nil:
			handle = C.shim_create_agent_sibling(C.int(parentKey.handle), C.ulonglong(parentKey.token), u16ptr(u), C.int(len(u)))
		case agent:
			handle = C.shim_create_agent_browser(u16ptr(u), C.int(len(u)))
		default:
			handle = C.shim_create_fetch_browser(u16ptr(u), C.int(len(u)))
		}
		runtime.KeepAlive(u)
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
			cause := C.GoString(C.shim_creation_error())
			if cause == "sibling_parent_unavailable" || cause == "sibling_context_unavailable" {
				return siblingRefusal(cause)
			}
			return fmt.Errorf("cef: windowless creation failed or retained: cause=%s", cause)
		}
		if !key.Valid() || key.handle != Handle(handle) {
			// A missing identity after reported creation cannot prove retirement.
			t.state.update(func(o *WindowlessCreationObservation) { o.Terminal = false })
			return errors.New("cef: windowless browser has no matching retained native identity")
		}
		s := &FetchSession{host: h, handle: Handle(handle), key: key, events: make(chan Event, fetchEventBuffer), owner: t}
		// Registration takes the buffered observations under one fetchRegistry.mu hold, so none falls between.
		registered = s
		h.endCreationMetadata(s)
		t.state.update(func(o *WindowlessCreationObservation) { o.Session = s })
		h.log.Info("cef.fetch.created", "module", moduleBrowser, "handle", s.handle, "browser_key", key.String(), "agent", agent,
			"sibling_of", parentKey.String())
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

// goWindowlessMetadata receives an agent page's main-frame address (field 1)
// or title (field 2) for the exact live native incarnation epoch:token.
//
//export goWindowlessMetadata
func goWindowlessMetadata(epoch, token C.ulonglong, handle, field C.int, str *C.ushort, length C.int) {
	owner, ok := nativeHosts.Load(uint64(epoch))
	if !ok {
		return
	}
	owner.(*Host).deliverWindowlessMetadata(BrowserKey{uint64(epoch), uint64(token), Handle(handle)}, int(field), decodeUTF16(str, length))
}
