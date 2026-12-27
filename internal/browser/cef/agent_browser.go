//go:build windows || darwin || linux

package cef

// agent_browser.go covers agent navigation and input.

/*
#include "shim.h"
int shim_agent_frame_max_bytes(void);
int shim_agent_frame_target_live(int handle);
int shim_agent_frame_store(int handle, const void* bgra, int width, int height);
int shim_agent_bench_open(void);
void shim_agent_bench_retire(int handle);
*/
import "C"

import (
	"context"
	"fmt"
	"time"
)

// agentFrameWait bounds how long Capture waits for a frame painted after the
// request; the windowless browser paints on its own timer.
const agentFrameWait = 2 * time.Second

// AgentSession is one headless agent browser: the windowless, in-memory-context
// browser of web_fetch, plus native input and screenshots. It has no view and
// no window, so nothing an agent does with it reaches the operator's screen,
// cursor, focus or profile.
type AgentSession struct{ *FetchSession }

// OpenAgentBrowser creates a headless agent browser that starts loading url.
// The native layer verifies its request context is neither profile's and is in
// memory; otherwise the browser is closed and the cause returned.
func (h *Host) OpenAgentBrowser(ctx context.Context, url string) (*AgentSession, error) {
	t := h.OpenAgentBrowserTicket(ctx, url)
	o, err := t.Wait(ctx)
	if err != nil {
		t.Abandon()
		return nil, err
	}
	return o.Session, nil
}

// Handle is the native handle, for logs and read correlation only.
func (s *AgentSession) Handle() Handle { return s.handle }

func (s *AgentSession) agentInput(ctx context.Context, unit string, call func(C.int) C.int) error {
	return s.host.sendUnobservedInput(ctx, s.handle, unit, s.windowlessCall, func() error {
		if call(C.int(s.handle)) == 0 {
			return &DispatchError{Code: "agent_browser_gone", Cause: fmt.Errorf("cef: agent browser %d is closed (%s)", s.handle, unit)}
		}
		return nil
	})
}

func (s *AgentSession) Navigate(ctx context.Context, url string) error {
	return s.windowlessCall(ctx, func() error {
		u := utf16Units(url)
		accepted := C.shim_load_url(C.int(s.handle), u16ptr(u), C.int(len(u)))
		if accepted == 0 {
			return fmt.Errorf("cef: navigation refused: agent browser %d main frame unavailable", s.handle)
		}
		return nil
	})
}

func (s *AgentSession) Back(ctx context.Context) error {
	return s.history(ctx, "back", func(h C.int) C.int { return C.shim_go_back(h) })
}

func (s *AgentSession) Forward(ctx context.Context) error {
	return s.history(ctx, "forward", func(h C.int) C.int { return C.shim_go_forward(h) })
}

func (s *AgentSession) history(ctx context.Context, direction string, call func(C.int) C.int) error {
	return s.windowlessCall(ctx, func() error {
		if call(C.int(s.handle)) == 0 {
			return &DispatchError{Code: "no_history", Cause: fmt.Errorf("cef: no %s history", direction)}
		}
		return nil
	})
}

func (s *AgentSession) Reload(ctx context.Context) error {
	return s.windowlessCall(ctx, func() error { C.shim_reload(C.int(s.handle)); return nil })
}

// Stop cancels the load in flight; windowlessCall's guard refuses a browser
// whose key is retired or whose session is abandoned, as it does for Reload.
func (s *AgentSession) Stop(ctx context.Context) error {
	return s.windowlessCall(ctx, func() error { C.shim_stop_load(C.int(s.handle)); return nil })
}

func (s *AgentSession) MouseMove(ctx context.Context, x, y int32) error {
	return s.agentInput(ctx, "mouse_move", func(h C.int) C.int { return C.shim_agent_mouse_move(h, C.int(x), C.int(y)) })
}

func (s *AgentSession) Click(ctx context.Context, x, y int32) error {
	return s.agentInput(ctx, "click", func(h C.int) C.int { return C.shim_agent_mouse_click(h, C.int(x), C.int(y)) })
}

func (s *AgentSession) Wheel(ctx context.Context, x, y, dx, dy int32) error {
	return s.agentInput(ctx, "wheel", func(h C.int) C.int {
		return C.shim_agent_mouse_wheel(h, C.int(x), C.int(y), C.int(dx), C.int(dy))
	})
}

// Keys dispatches one coherent stroke (or surrogate pair) as one native unit.
func (s *AgentSession) Keys(ctx context.Context, events []KeyInput) error {
	sequence := append([]KeyInput(nil), events...)
	return s.host.sendUnobservedInput(ctx, s.handle, "key", s.windowlessCall, func() error {
		for i, e := range sequence {
			if C.shim_agent_key(C.int(s.handle), C.int(e.EventType), C.int(e.WindowsKeyCode), C.int(e.Modifiers), C.ushort(e.Character)) == 0 {
				return &DispatchError{Code: "agent_browser_gone", EffectStarted: i > 0, Cause: fmt.Errorf("cef: agent browser %d is closed (key)", s.handle)}
			}
		}
		return nil
	})
}
