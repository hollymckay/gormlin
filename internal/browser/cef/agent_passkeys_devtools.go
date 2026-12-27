//go:build windows || darwin || linux

package cef

// agent_passkeys_devtools.go covers passkey DevTools transport.

/*
#include <stdint.h>
#include <stdlib.h>
#include "shim.h"
extern int shim_agent_passkeys_attach(int handle, uint64_t bridge);
extern int shim_agent_passkeys_send(uint64_t bridge, const char* message, int size);
extern void shim_agent_passkeys_detach(uint64_t bridge);
*/
import "C"

import (
	"context"
	"encoding/json"
	"runtime"
	"sync"
	"sync/atomic"
	"unsafe"
)

type passkeyReply struct {
	result json.RawMessage
	ok     bool
}

// agentDevTools is one bridge on an agent page's in-process DevTools channel:
// its replies and events reach only it, and after drop none does. event runs
// on the CEF UI thread under mu for each message that is no reply, so it must
// not block or call back into the bridge (lock order: bridge, then handler).
type agentDevTools struct {
	id      uint64
	session *AgentSession
	base    int
	event   func(message []byte)

	mu      sync.Mutex
	next    int
	pending map[int]chan passkeyReply
	closed  bool
}

var (
	agentPasskeyID      atomic.Uint64
	agentPasskeyMu      sync.Mutex
	agentPasskeyBridges = map[uint64]*agentDevTools{}
)

func newAgentDevTools(s *AgentSession, base int, event func([]byte)) *agentDevTools {
	return &agentDevTools{id: agentPasskeyID.Add(1), session: s, base: base, event: event, pending: map[int]chan passkeyReply{}}
}

// attach registers the bridge on its page; a failure leaves it dropped and unregistered.
func (b *agentDevTools) attach(ctx context.Context) error {
	agentPasskeyMu.Lock()
	agentPasskeyBridges[b.id] = b
	agentPasskeyMu.Unlock()
	if err := b.session.windowlessCall(ctx, func() error {
		if C.shim_agent_passkeys_attach(C.int(b.session.handle), C.uint64_t(b.id)) == 0 {
			return ErrPasskeys
		}
		return nil
	}); err != nil {
		b.drop()
		return ErrPasskeys
	}
	return nil
}

// detach fences the bridge, then releases its registration; it runs also after the page has retired.
func (b *agentDevTools) detach(ctx context.Context) {
	b.drop()
	_, _ = b.session.host.Dispatch(ctx, DispatchContent, func() error { return nil }, func() error {
		C.shim_agent_passkeys_detach(C.uint64_t(b.id))
		return nil
	}).Wait(ctx)
}

// drop fences the bridge: no reply or event is delivered after it.
func (b *agentDevTools) drop() {
	agentPasskeyMu.Lock()
	delete(agentPasskeyBridges, b.id)
	agentPasskeyMu.Unlock()
	b.mu.Lock()
	b.closed = true
	for id, ch := range b.pending {
		delete(b.pending, id)
		close(ch)
	}
	b.mu.Unlock()
}

func (b *agentDevTools) isClosed() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.closed
}

// call sends one DevTools method on the page and waits for its reply under ctx.
func (b *agentDevTools) call(ctx context.Context, method string, params any) (json.RawMessage, error) {
	b.mu.Lock()
	if b.closed {
		b.mu.Unlock()
		return nil, ErrPasskeys
	}
	// Ids start high so no reply to another in-process DevTools caller of the page is taken for this bridge's.
	b.next++
	id := b.base + b.next
	reply := make(chan passkeyReply, 1)
	b.pending[id] = reply
	b.mu.Unlock()
	defer func() {
		b.mu.Lock()
		delete(b.pending, id)
		b.mu.Unlock()
	}()
	message, err := json.Marshal(map[string]any{"id": id, "method": method, "params": params})
	if err != nil {
		return nil, ErrPasskeys
	}
	if err := b.session.windowlessCall(ctx, func() error {
		p := C.CString(string(message))
		defer C.free(unsafe.Pointer(p))
		if C.shim_agent_passkeys_send(C.uint64_t(b.id), p, C.int(len(message))) == 0 {
			return ErrPasskeys
		}
		return nil
	}); err != nil {
		return nil, ErrPasskeys
	}
	runtime.KeepAlive(message)
	select {
	case r, open := <-reply:
		if !open || !r.ok {
			return nil, ErrPasskeys
		}
		return r.result, nil
	case <-ctx.Done():
		return nil, ErrPasskeys
	}
}

// deliver routes one DevTools message: a reply to its pending call, or an event to the bridge's handler.
func (b *agentDevTools) deliver(message []byte) {
	var m struct {
		ID     *int            `json:"id"`
		Result json.RawMessage `json:"result"`
		Error  json.RawMessage `json:"error"`
	}
	if json.Unmarshal(message, &m) != nil {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.closed {
		return
	}
	if m.ID != nil {
		if ch, ok := b.pending[*m.ID]; ok {
			delete(b.pending, *m.ID)
			ch <- passkeyReply{result: m.Result, ok: m.Error == nil && m.Result != nil}
		}
		return
	}
	if b.event != nil {
		b.event(message)
	}
}

//export goCefAgentPasskeyMessage
func goCefAgentPasskeyMessage(bridge C.ulonglong, message unsafe.Pointer, size C.int) {
	agentPasskeyMu.Lock()
	b := agentPasskeyBridges[uint64(bridge)]
	agentPasskeyMu.Unlock()
	if b == nil || message == nil || size <= 0 || int(size) > passkeyReplyMax {
		return
	}
	b.deliver(C.GoBytes(message, size))
}
