//go:build windows || darwin || linux

package cef

import (
	"context"
	"errors"
	"fmt"
	"sync"
)

// WindowlessCreationObservation separates a usable result from native resource
// retirement. Error does not imply Terminal: a failed create can still own a
// pending native reservation or a browser awaiting its exact close callback.
type WindowlessCreationObservation struct {
	Key                                                      BrowserKey
	Session                                                  *FetchSession
	Settled, Ready, Created, Closed, Terminal, EffectStarted bool
	Error                                                    error
	Close                                                    *CloseTicket
}

// WindowlessCreationTicket retains the result and cleanup owner after any
// caller stops waiting. Abandon requests only internal windowless cleanup.
type WindowlessCreationTicket struct {
	host        *Host
	agent       bool
	state       retainedObservation[WindowlessCreationObservation]
	dispatch    *DispatchTicket
	abandonOnce sync.Once
	abandoned   chan struct{}
	retired     chan struct{}
	metadata    PageMetadata // protected by fetchRegistry.mu; written only by deliverWindowlessMetadata
}

// PageMetadata is an agent page's latest native main-frame address and
// browser title. It is never the requested URL or a script readback; an
// observed clear is an empty value with its Observed flag set.
type PageMetadata struct {
	Address, Title                 string
	AddressObserved, TitleObserved bool
	Revision                       uint64 // accepted native observations
}

// PageMetadata is the latest observation, readable before publication and
// when the page's event stream is full.
func (t *WindowlessCreationTicket) PageMetadata() PageMetadata {
	fetchRegistry.mu.Lock()
	defer fetchRegistry.mu.Unlock()
	return t.metadata
}

// PageMetadata is this page's latest native address and title.
func (s *FetchSession) PageMetadata() PageMetadata { return s.owner.PageMetadata() }

// ErrSiblingParentUnavailable refuses a sibling whose parent is not a live
// agent page of this Host; no fresh or global context is used instead.
var ErrSiblingParentUnavailable = errors.New("cef: sibling parent is not a live agent page")

func siblingRefusal(cause string) error {
	return &DispatchError{Code: "sibling_parent_unavailable", Cause: fmt.Errorf("%w: %s", ErrSiblingParentUnavailable, cause)}
}

// siblingParent is parent's exact key when it is a published, unabandoned,
// unretired agent page of h. It runs on the UI thread at admission.
func (h *Host) siblingParent(parent *AgentSession) (BrowserKey, error) {
	if parent == nil || parent.FetchSession == nil || parent.owner == nil {
		return BrowserKey{}, siblingRefusal("no parent page")
	}
	p := parent.owner
	if p.host != h || parent.host != h {
		return BrowserKey{}, siblingRefusal("the parent belongs to another host")
	}
	if !p.agent {
		return BrowserKey{}, siblingRefusal("the parent is not an agent page")
	}
	select {
	case <-p.abandoned:
		return BrowserKey{}, siblingRefusal("the parent is closing")
	case <-p.retired:
		return BrowserKey{}, siblingRefusal("the parent is retired")
	default:
	}
	o, _ := p.Observe()
	if !o.Ready || o.Terminal || o.Session != parent.FetchSession || o.Key != parent.key {
		return BrowserKey{}, siblingRefusal("the parent is not a live published page")
	}
	return o.Key, nil
}

func (t *WindowlessCreationTicket) Observe() (WindowlessCreationObservation, <-chan struct{}) {
	return t.state.observe()
}
func (t *WindowlessCreationTicket) Dispatch() *DispatchTicket { return t.dispatch }
func (t *WindowlessCreationTicket) Retired() <-chan struct{}  { return t.retired }
func (t *WindowlessCreationTicket) Abandon() {
	t.abandonOnce.Do(func() { close(t.abandoned) })
}
func (t *WindowlessCreationTicket) Wait(ctx context.Context) (WindowlessCreationObservation, error) {
	o, err := waitObservation(ctx, &t.state, func(o WindowlessCreationObservation) bool {
		return o.Ready || o.Error != nil || (o.Terminal && o.Settled)
	})
	if err != nil {
		d, _ := t.dispatch.Observe()
		if d.Settled && d.Error != nil {
			return o, d.Error
		}
		return o, &DispatchError{Code: "effect_interrupted", EffectStarted: d.EffectStarted || d.ExecutionClaimed, Cause: err}
	}
	if o.Error != nil {
		return o, o.Error
	}
	select {
	case <-t.abandoned:
		return o, ErrCloseTargetGone
	default:
	}
	if o.Terminal || !o.Ready {
		return o, ErrCloseTargetGone
	}
	return o, nil
}

// AgentCreationTicket is the typed agent projection of the same retained
// windowless owner. It does not start another native operation.
type AgentCreationTicket struct{ *WindowlessCreationTicket }
type AgentCreationObservation struct {
	WindowlessCreationObservation
	Session *AgentSession
}

func agentCreationObservation(o WindowlessCreationObservation) AgentCreationObservation {
	a := AgentCreationObservation{WindowlessCreationObservation: o}
	if o.Session != nil {
		a.Session = &AgentSession{o.Session}
	}
	return a
}
func (t *AgentCreationTicket) Observe() (AgentCreationObservation, <-chan struct{}) {
	o, changed := t.WindowlessCreationTicket.Observe()
	return agentCreationObservation(o), changed
}
func (t *AgentCreationTicket) Wait(ctx context.Context) (AgentCreationObservation, error) {
	o, err := t.WindowlessCreationTicket.Wait(ctx)
	return agentCreationObservation(o), err
}
func (h *Host) OpenAgentBrowserTicket(ctx context.Context, url string) *AgentCreationTicket {
	return &AgentCreationTicket{h.createWindowless(ctx, url, true)}
}

// OpenAgentSiblingTicket opens a page in parent's actual request context, so
// the two share storage and nothing else does. A stale, closing, foreign or
// non-agent parent is refused before any context or browser is created.
func (h *Host) OpenAgentSiblingTicket(ctx context.Context, parent *AgentSession, url string) *AgentCreationTicket {
	if parent == nil {
		parent = &AgentSession{}
	}
	return &AgentCreationTicket{h.createWindowlessFrom(ctx, url, true, parent)}
}
