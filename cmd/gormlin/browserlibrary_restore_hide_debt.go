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

// A waiter giving up is not a refusal. Nor is an interrupted guard whose
// DispatchError reports uncertainty even though the visibility call never ran.
func restoreHideRefused(o cef.DispatchObservation) bool {
	var dispatch *cef.DispatchError
	return o.Settled && o.Error != nil && !o.EffectStarted &&
		(!errors.As(o.Error, &dispatch) || (!dispatch.EffectStarted && dispatch.Code != "effect_interrupted"))
}

// A fresh caller can retry a refused hide. If the browser is already gone,
// discard only the prior caller's before-start cancellation; all other results
// still go through Wait, including a retained refusal of the exact key.
func retryRestoreHide(ctx context.Context, ticket *cef.DispatchTicket, retired bool) bool {
	if ticket == nil || ctx.Err() != nil {
		return false
	}
	o, _ := ticket.Observe()
	return restoreHideRefused(o) && (!retired || errors.Is(o.Error, context.Canceled) || errors.Is(o.Error, context.DeadlineExceeded))
}

// browserGuard checks the native token before the selection guard. Only a
// settled refusal of that token plus the host's exact close record pays the
// debt. Wait can return a settled result even when this caller was canceled.
func restoreHideWaitError(ctx context.Context, o cef.DispatchObservation, waitErr error, retired bool) error {
	if !retired || !restoreHideRefused(o) || !errors.Is(o.Error, cef.ErrCloseTargetGone) {
		return waitErr
	}
	return ctx.Err()
}
