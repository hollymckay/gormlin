//go:build windows || darwin || linux

package cef

import (
	"context"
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
	state       retainedObservation[WindowlessCreationObservation]
	dispatch    *DispatchTicket
	abandonOnce sync.Once
	abandoned   chan struct{}
	retired     chan struct{}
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
	return &AgentCreationTicket{h.createWindowless(ctx, url, "", true)}
}
