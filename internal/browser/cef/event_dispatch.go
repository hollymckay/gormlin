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

// deliverWindowlessMetadata records an agent page's observed address (field
// 1) or title (field 2) and offers it on that page's own stream only, so it
// reaches no shell fan-out, no Events() consumer and no log. A key that is not
// the registered session's exact incarnation, or a retired page, is discarded.
func (h *Host) deliverWindowlessMetadata(key BrowserKey, field int, value string) {
	if field != 1 && field != 2 {
		return
	}
	fetchRegistry.mu.Lock()
	defer fetchRegistry.mu.Unlock()
	s := fetchRegistry.sessions[key.handle]
	if s == nil || s.host != h || s.key != key || s.eventsClosed || s.owner == nil || !s.owner.agent {
		creationMetadata[h].buffer(key, field, value)
		return
	}
	s.offerMetadata(applyMetadata(&s.owner.metadata, key, field, value))
}

// applyMetadata records field's value in m and returns its stream notice.
func applyMetadata(m *PageMetadata, key BrowserKey, field int, value string) Event {
	ev := Event{Key: key, Handle: key.handle}
	if field == 1 {
		m.Address, m.AddressObserved = value, true
		ev.Kind, ev.Address = EventAddress, value
	} else {
		m.Title, m.TitleObserved = value, true
		ev.Kind, ev.Title = EventTitle, value
	}
	m.Revision++
	return ev
}

// offerMetadata drops the notice on a full stream; PageMetadata still holds the value.
func (s *FetchSession) offerMetadata(ev Event) {
	select {
	case s.events <- ev:
	default:
	}
}

// creationMetadataKeys bounds the distinct native keys one creation buffers;
// a key past it is discarded, as it cannot be the creation's own once one is.
const creationMetadataKeys = 4

// pendingMetadata is one native key's observations in arrival order, at most
// the latest address and the latest title.
type pendingMetadata struct {
	key    BrowserKey
	fields []int
	values [3]string
}

// windowlessCreationMetadata buffers observations that arrive while one
// host's synchronous windowless creation runs on the UI thread, before its
// session is registered; only the creation's exact key is ever applied.
type windowlessCreationMetadata struct{ pending []pendingMetadata }

// creationMetadata is each host's in-progress creation buffer; protected by fetchRegistry.mu.
var creationMetadata = map[*Host]*windowlessCreationMetadata{}

func (b *windowlessCreationMetadata) buffer(key BrowserKey, field int, value string) {
	if b == nil || !key.Valid() {
		return
	}
	i := 0
	for i < len(b.pending) && b.pending[i].key != key {
		i++
	}
	if i == len(b.pending) {
		if i == creationMetadataKeys {
			return
		}
		b.pending = append(b.pending, pendingMetadata{key: key})
	}
	p := &b.pending[i]
	for j, f := range p.fields {
		if f == field {
			p.fields = append(p.fields[:j], p.fields[j+1:]...)
			break
		}
	}
	p.fields = append(p.fields, field)
	p.values[field] = value
}

// beginCreationMetadata opens h's buffer for one creation; the UI thread runs one at a time.
func (h *Host) beginCreationMetadata() {
	fetchRegistry.mu.Lock()
	creationMetadata[h] = &windowlessCreationMetadata{}
	fetchRegistry.mu.Unlock()
}

// endCreationMetadata closes h's buffer, registering s (nil on failure) and
// applying only its exact key's buffered observations, in arrival order.
func (h *Host) endCreationMetadata(s *FetchSession) {
	fetchRegistry.mu.Lock()
	defer fetchRegistry.mu.Unlock()
	b := creationMetadata[h]
	delete(creationMetadata, h)
	if s == nil {
		return
	}
	fetchRegistry.sessions[s.handle] = s
	if b == nil || s.owner == nil || !s.owner.agent {
		return
	}
	for _, p := range b.pending {
		if p.key != s.key {
			continue
		}
		for _, f := range p.fields {
			s.offerMetadata(applyMetadata(&s.owner.metadata, s.key, f, p.values[f]))
		}
	}
}
