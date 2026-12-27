package codex

import (
	"fmt"

	"github.com/jeffpierce/gormlin/internal/seam"
	"time"
)

// moveCommands sends the foreground commands Codex still waited on to the
// background. It runs before settle, whose cancel would stop them.
func (h *hostDispatch) moveCommands() {
	if h.control == nil || h.control.MoveCommands == nil {
		return
	}
	for id, c := range h.calls {
		if c.response == nil {
			h.control.MoveCommands(seam.OpaqueID(id)) // moves all of the operation's
			return
		}
	}
}

// A remote interrupt can beat local process cleanup by a few milliseconds.
// Drain actual host results before the terminal frame; never invent completion
// or block the operator indefinitely on a handler that ignores cancellation.
func (h *hostDispatch) settle(a *Adapter, sink seam.StreamSink, seq *int64, messageID seam.OpaqueID) error {
	h.cancel()
	h.cancelPendingMCPIntents(fmt.Errorf("host operation ended before native MCP intent was matched"))
	if h.inFlight == 0 {
		return nil
	}
	// Codex's turn is over and it waits for none of these calls: their results
	// go to the transcript only.
	for _, c := range h.calls {
		for _, reply := range c.replies {
			reply(nil, fmt.Errorf("host turn closed"))
		}
		c.replies = nil
	}
	timer := time.NewTimer(2 * time.Second)
	defer timer.Stop()
	for h.inFlight > 0 {
		select {
		case done := <-h.done:
			if err := h.complete(a, done, sink, seq, messageID); err != nil {
				return err
			}
		case <-timer.C:
			h.log.Warn("codex: cancelled host tool settlement expired", "receipt", true, "thread_id", h.session.ProviderSessionID, "turn_id", h.session.ProviderTurnID, "remaining", h.inFlight, "result", "incomplete", "effect", "in-flight tool calls abandoned")
			return nil
		}
	}
	return nil
}
