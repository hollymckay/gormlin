//go:build windows || darwin || linux

package cef

import (
	"context"
	"log/slog"
)

// dispatchEvent is called by goCefEvent (events.go), which may run on any
// CEF-internal thread. It logs the event, forwards it to Events() (dropping
// with a log line rather than blocking a CEF thread forever if the
// consumer is not keeping up), and tracks live handles / resolves Close()
// waiters on CREATED / BeforeClose.
func (h *Host) dispatchEvent(ev Event) {
	if ev.Kind >= EventFetchLoadEnd && ev.Kind <= EventFetchClosed {
		if ev.Kind == EventFetchClosed {
			h.noteDocumentReplaced(ev.Handle)
		}
		h.deliverFetchEvent(ev)
		return
	}
	if ev.Kind == EventDownload {
		level := slog.LevelDebug
		if ev.Download.State == "awaiting_save_as" || ev.Download.State == "complete" || ev.Download.State == "cancelled" {
			level = slog.LevelInfo
		} else if ev.Download.State == "interrupted" || ev.Download.State == "failed" {
			level = slog.LevelWarn
		}
		h.log.Log(context.Background(), level, "cef.download", "module", moduleBrowser, "handle", ev.Handle,
			"download_id", ev.Download.ID, "received_bytes", ev.Download.ReceivedBytes,
			"total_bytes", ev.Download.TotalBytes, "state", ev.Download.State,
			"interrupt_reason", ev.Download.InterruptReason, "failure", ev.Download.Failure)
	} else {
		attrs := []any{"module", moduleBrowser, "handle", ev.Handle, "kind", ev.Kind.String()}
		if ev.Kind == EventConsole {
			attrs = append(attrs, consoleLogAttrs(ev.Console)...)
		} else if ev.Kind == EventKeyboardReturn {
			attrs = append(attrs, "aux", ev.KeyboardReturnAux, "decision", ev.KeyboardReturn)
		}
		h.log.Info("cef.event", attrs...)
	}
	if ev.Kind == EventConsole {
		// Logged above and read by nobody else. A chatty page would fill the
		// queue below and push out page loads, closes and permission requests.
		return
	}

	select {
	case h.events <- ev:
	default:
		h.log.Warn("cef.event.dropped", "effect", "event_not_delivered_to_consumers", "module", moduleBrowser, "handle", ev.Handle, "kind", ev.Kind.String())
	}

	h.offerShellEvent(ev)
	switch ev.Kind {
	case EventCreated:
		h.mu.Lock()
		delete(h.closedAcks, ev.Handle)
		h.handles[ev.Handle] = struct{}{}
		h.mu.Unlock()
		h.clearRendererGone(ev.Handle)
	case EventRenderGone:
		h.markRendererGone(ev.Handle, ev.RenderGone)
	case EventLoadStart:
		// A main-frame load has begun, so a replacement renderer is running.
		// Observed recovery, not an assumed one -- the fence is only lifted by
		// this engine callback, never by the navigate command that asked for it.
		h.clearRendererGone(ev.Handle)
	case EventBeforeClose:
		h.failObservedRendererReads(ev.Handle, "closed")
		h.noteDocumentReplaced(ev.Handle)
		h.mu.Lock()
		delete(h.handles, ev.Handle)
		delete(h.rendererGone, ev.Handle)
		h.closedAcks[ev.Handle] = struct{}{}
		waiters := h.closeWaiters[ev.Handle]
		delete(h.closeWaiters, ev.Handle)
		h.mu.Unlock()
		for _, w := range waiters {
			close(w)
		}
	}
}
