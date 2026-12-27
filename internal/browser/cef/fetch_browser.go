//go:build windows || darwin || linux

package cef

import (
	"context"
	"errors"
	"fmt"
	"sync"
)

// fetchEventBuffer bounds one session's undelivered events. A full buffer
// drops progress with a log line. A terminal event displaces progress instead,
// so even a popup or download storm cannot lose the close notification.
const fetchEventBuffer = 16

// fetchRegistry maps live web_fetch handles to their sessions. It is
// package-level because exactly one Host runs per process (see activeHost).
var fetchRegistry = struct {
	mu       sync.Mutex
	sessions map[Handle]*FetchSession
}{sessions: map[Handle]*FetchSession{}}

// FetchSession is one windowless browser with its own in-memory request
// context. It shares no cookies, cache, logins or storage with the content
// or shell profile and persists nothing.
type FetchSession struct {
	host         *Host
	handle       Handle
	key          BrowserKey
	events       chan Event
	owner        *WindowlessCreationTicket
	eventsClosed bool // protected by fetchRegistry.mu
}

// OpenFetchBrowser creates a windowless browser and starts loading url in it.
// The native layer verifies its request context is neither profile's and is held
// in memory; otherwise the browser is closed and the cause returned. language,
// when not empty, is set as the Accept-Language of this browser's private
// request context (an Accept-Language value such as "ja-JP,ja;q=0.9"). before,
// when not nil, runs while the browser has made no request yet; its error
// closes the browser. An agent browser (headless browsing) is the same browser
// that also keeps its frame and takes input.
func (h *Host) OpenFetchBrowser(ctx context.Context, url, language string, before func(*FetchSession) error) (*FetchSession, error) {
	t := h.createWindowless(ctx, "about:blank", false)
	o, err := t.Wait(ctx)
	if err == nil && language != "" {
		err = o.Session.setLanguage(ctx, language)
	}
	if err == nil && before != nil {
		err = before(o.Session)
	}
	if err == nil {
		err = o.Session.load(ctx, url)
	}
	if err != nil {
		// The ticket, not this interrupted waiter, owns any eventual browser.
		t.Abandon()
		return nil, err
	}
	return o.Session, nil
}

// Events delivers this session's load, refusal, renderer and close events.
func (s *FetchSession) Events() <-chan Event { return s.events }

// Eval runs expression in the page's main frame and returns its string result
// with the renderer context that executed it. A non-nil expected pins the
// evaluation to that renderer context; a successor context is refused.
func (s *FetchSession) Eval(ctx context.Context, expected *ReadContext, expression string) (string, ReadContext, error) {
	res, err := s.host.ReadContextEval(ctx, s.handle, expected, expression)
	return res.Value, res.Context, err
}

func (s *FetchSession) EvalBundled(ctx context.Context, expected *ReadContext, expression string) (string, ReadContext, error) {
	res, err := s.host.ReadBundledScriptEval(ctx, s.handle, expected, expression)
	return res.Value, res.Context, err
}

// Close destroys the browser and waits for the native close to finish, or for
// ctx to end first. The Closed event is also delivered on Events.
func (s *FetchSession) Close(ctx context.Context) error {
	s.owner.Abandon()
	if ctx == nil {
		ctx = context.Background()
	}
	select {
	case <-s.owner.Retired():
		return nil
	case <-ctx.Done():
		select {
		case <-s.owner.Retired():
			return nil
		default:
		}
		// Join the original failure to the shutdown census even if the
		// caller stopped waiting long before the app started quitting.
		owner, _ := s.owner.Observe()
		if owner.Close == nil {
			return fmt.Errorf("cef: fetch browser %d close not confirmed (browser_key=%s cleanup_pending): %w",
				s.handle, s.key.String(), ctx.Err())
		}
		closeState, _ := owner.Close.Observe()
		return fmt.Errorf("cef: fetch browser %d close not confirmed (browser_key=%s attempt=%d requested=%t closed=%t declined=%t close_error=%v): %w",
			s.handle, s.key.String(), closeState.Attempt, closeState.Requested, closeState.Closed, closeState.Declined, closeState.Error, ctx.Err())
	}
}

// Closed is an exact native terminal witness, independent of the event buffer.
func (s *FetchSession) Closed() <-chan struct{} { return s.owner.Retired() }

func (s *FetchSession) windowlessCall(ctx context.Context, effect func() error) error {
	owned := s.host.browserGuard(s.key, func() error {
		if err := checkInputGuard(ctx); err != nil {
			return err
		}
		select {
		case <-s.owner.abandoned:
			return ErrCloseTargetGone
		default:
			return nil
		}
	})
	guard := func() error {
		if err := owned(); err != nil {
			var dispatchErr *DispatchError
			if errors.As(err, &dispatchErr) {
				return err
			}
			return &DispatchError{Code: "agent_browser_gone", Cause: err}
		}
		return nil
	}
	_, err := s.host.Dispatch(ctx, DispatchContent, guard, effect).Wait(ctx)
	return err
}

func (h *Host) deliverFetchEvent(ev Event) {
	fetchRegistry.mu.Lock()
	s := fetchRegistry.sessions[ev.Handle]
	if s == nil {
		fetchRegistry.mu.Unlock()
		h.log.Warn("cef.fetch.event.unowned", "effect", "event_dropped", "module", moduleBrowser, "handle", ev.Handle, "kind", ev.Kind)
		return
	}
	defer fetchRegistry.mu.Unlock()
	if s.eventsClosed {
		return
	}
	if ev.Kind == EventFetchClosed {
		s.publishClosedEvent()
		return
	}
	select {
	case s.events <- ev:
	default:
		h.log.Warn("cef.fetch.event.dropped", "effect", "event_dropped_fetch_may_stall", "module", moduleBrowser, "handle", ev.Handle,
			"kind", ev.Kind, "cause", "session event buffer full")
	}
}

// fetchRegistry.mu serializes event producers. A terminal event displaces one
// progress event if needed, so a full event buffer cannot strand its consumer.
func (s *FetchSession) publishClosedEvent() {
	if s.eventsClosed {
		return
	}
	s.eventsClosed = true
	select {
	case s.events <- Event{Kind: EventFetchClosed, Handle: s.handle}:
		return
	default:
	}
	select {
	case <-s.events:
	default:
	}
	s.events <- Event{Kind: EventFetchClosed, Handle: s.handle}
}

func (s *FetchSession) retireWindowless() {
	fetchRegistry.mu.Lock()
	defer fetchRegistry.mu.Unlock()
	if fetchRegistry.sessions[s.handle] == s {
		delete(fetchRegistry.sessions, s.handle)
	}
	s.publishClosedEvent()
}
