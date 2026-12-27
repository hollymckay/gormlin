package main

import (
	"context"
	"errors"

	cef "github.com/jeffpierce/gormlin/internal/browser/cef"
)

// carryRestoreHideDebtLocked moves the hide a replaced selection still owed
// onto a pre-claimed owner installed over it, so replacing that selection never
// drops the debt. Only the debt moves; no activation or ticket does. The caller
// holds b.mu and s is not yet visible to its own activation.
func carryRestoreHideDebtLocked(s, prior *browserTabRestoreState) {
	if s != nil && prior != nil && prior != s && prior.hideKey.Valid() && !s.hideKey.Valid() {
		s.hideKey, s.hideID = prior.hideKey, prior.hideID
	}
}

// forgetRestoreHideDebtLocked clears the hide this selection paid only while
// it still names the exact browser: a debt a newer claim recorded stays.
func forgetRestoreHideDebtLocked(s *browserTabRestoreState, key cef.BrowserKey, id string) {
	if s.hideKey == key && s.hideID == id {
		s.hideKey, s.hideID = cef.BrowserKey{}, ""
	}
}

// recordRestoreHideDebtLocked records on the selection about to be published
// the one browser still on screen as a result of the move, and reports whether
// that browser is a predecessor's unresolved debt rather than the tab left
// active. The browser on screen is not always the logically active one: a
// pending selection that never hid its own predecessor never reached its
// presentation, so the browser it inherited is the visible one. A presentation
// already queued has paid that hide and left no debt, and the replaced tab
// itself is then on screen. A hide naming the tab being presented is never
// carried (X->Y->X must not hide itself), and neither is one the host has
// already retired: a closed browser cannot be on screen. Caller holds b.mu.
func (b *browserWiring) recordRestoreHideDebtLocked(s *browserTabRestoreState, target *browserTabState) (inherited bool) {
	if old := b.tabs[b.activeHandle]; old != nil && old.Handle != target.Handle {
		switch prior := old.selection; {
		case prior != nil && prior != s && prior.hideKey.Valid() &&
			prior.hideKey != target.Key && !s.host.BrowserClosed(prior.hideKey):
			s.hideKey, s.hideID, inherited = prior.hideKey, prior.hideID, true
		case old.Key.Valid() && !s.host.BrowserClosed(old.Key):
			s.hideKey, s.hideID = old.Key, old.ID
		default:
			s.hideKey, s.hideID = cef.BrowserKey{}, ""
		}
	} else if s.hideKey == target.Key || (s.hideKey.Valid() && s.host.BrowserClosed(s.hideKey)) {
		s.hideKey, s.hideID = cef.BrowserKey{}, ""
	} else {
		inherited = s.hideKey.Valid()
	}
	return inherited
}

// restoreHideSettledNoEffect reports a retained hide that the host settled
// without starting its effect, naming that refusal. A waiter that gave up is
// not proof (its ticket is not settled), and a cancellation or deadline before
// start changed nothing but is not a refusal of the browser the debt names.
func restoreHideSettledNoEffect(ticket *cef.DispatchTicket) (error, bool) {
	if ticket == nil {
		return nil, false
	}
	o, _ := ticket.Observe()
	if !o.Settled || o.Error == nil || o.EffectStarted {
		return nil, false
	}
	if errors.Is(o.Error, context.Canceled) || errors.Is(o.Error, context.DeadlineExceeded) {
		return nil, false
	}
	return o.Error, true
}
