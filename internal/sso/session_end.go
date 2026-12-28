package sso

import (
	"time"
)

// The causes a session end reports. They are codes, never error text or an address: the detail stays in the
// authority's own cause (View) and in the receipt of the failure that caused the end.
const (
	EndOperator                = "operator"                  // the operator signed out
	EndConfigChanged           = "config_changed"            // the provider or client changed, in Admin or on disk
	EndSessionExpired          = CauseSessionExpired         // the ID token expired by the wall clock
	EndRefreshRefused          = "refresh_refused"           // the provider refused the refresh (a revoked grant shows here)
	EndRefreshFailed           = "refresh_failed"            // the refresh kept failing until the token expired
	EndRestoreRefused          = "restore_refused"           // at startup, the provider refused the sealed grant
	EndSealedSessionUnreadable = "sealed_session_unreadable" // at startup, the sealed sign-in could not be read
	EndOther                   = "other"                     // a sign-out for a reason with no code of its own
)

// SessionEnd says that the signed-in state ended and why. Every path that ends it reports one: the operator's
// sign-out, a provider change (Admin or a hand edit), the ID token's expiry, a refresh or restore the provider
// refused (where a revoked grant shows), and a sealed sign-in that could not be restored at startup. The secure
// browser retires what the ended session opened (its tabs, cookies and sealed jar).
type SessionEnd struct {
	Cause         string // one of the End codes
	Operator      bool   // the operator's own sign-out
	Subject       string // the signed-in subject's log reference, "" when none was signed in
	SealedRemoved bool   // the sealed sign-in is gone from disk
}

type sessionEndBox struct{ fn func(SessionEnd) }

type sessionEndingBox struct{ fn func(cause string) }

// SetSessionEndingHook gives the authority the function told the moment a signed-in state ends, before any storage
// work (removing the sealed sign-in) that the end then does. The secure browser takes its pages off screen there,
// so nothing waits on the disk or the key store first. It runs on the goroutine that ended the session, with no
// authority lock held, and must not block. Every end that calls it calls the session-end sink after.
func (a *Authority) SetSessionEndingHook(fn func(cause string)) {
	a.endingHook.Store(&sessionEndingBox{fn: fn})
}

// sessionEnding tells the hook, if any. The caller has already published the end in the authority's state.
func (a *Authority) sessionEnding(cause string) {
	if box := a.endingHook.Load(); box != nil && box.fn != nil {
		box.fn(cause)
	}
}

// SetSessionEndSink gives the authority the function told of every session end. It runs on the goroutine that
// ended the session, after the authority's state already shows it, with no authority lock held; it must not block.
// The sink owns the end's one receipt: with a sink set, the authority logs none of its own.
func (a *Authority) SetSessionEndSink(fn func(SessionEnd)) {
	a.endSink.Store(&sessionEndBox{fn: fn})
}

// sessionEnded tells the sink, or logs the end's receipt when there is none.
func (a *Authority) sessionEnded(end SessionEnd) {
	if box := a.endSink.Load(); box != nil && box.fn != nil {
		box.fn(end)
		return
	}
	a.log.Info("sso.sign_out", "receipt", true, "subject", end.Subject, "cause", end.Cause, "operator", end.Operator,
		"sealed_removed", end.SealedRemoved)
}

func endCause(reason string) string {
	switch reason {
	case EndOperator, EndConfigChanged, EndSessionExpired, EndRefreshRefused, EndRefreshFailed, EndRestoreRefused,
		EndSealedSessionUnreadable:
		return reason
	}
	return EndOther
}

// expiryCheckEvery is the backstop for the expiry timer. Timers do not count time a machine sleeps, so a timer can
// fire long after the token expired; this check reads the wall clock and ends such a session within one interval
// of the machine waking.
var expiryCheckEvery = 30 * time.Second

// armExpiryLocked ends the session at gen at its ID token's exact expiry, and starts the wall-clock backstop.
// installLocked arms it for each session it installs, so a refresh re-arms it; stopTimerLocked stops it.
func (a *Authority) armExpiryLocked(gen uint64, expiry time.Time) {
	a.expiryTimer = time.AfterFunc(max(expiry.Sub(a.now()), 0), func() { a.expire(gen, expiry) })
	go a.watchExpiry(gen, expiry, expiryCheckEvery)
}

// expire ends the session at gen once its ID token has expired. A timer that fires early (its clock and the
// wall clock disagree) re-arms for the time left.
func (a *Authority) expire(gen uint64, expiry time.Time) {
	a.mu.Lock()
	live := a.gen == gen && a.session != nil
	if live && a.now().Before(expiry) {
		a.expiryTimer = time.AfterFunc(expiry.Sub(a.now()), func() { a.expire(gen, expiry) })
		live = false
	}
	a.mu.Unlock()
	if live {
		// The sealed refresh token stays: a restart may still renew it, and the provider decides then.
		a.endSession(gen, EndSessionExpired, CauseSessionExpired, false)
	}
}

// watchExpiry is the wall-clock backstop: it ends the session at gen once its ID token has expired by the wall
// clock, if the timer has not. It stops when that session is replaced or ended, or the authority's lifetime ends.
func (a *Authority) watchExpiry(gen uint64, expiry time.Time, every time.Duration) {
	ticker := time.NewTicker(every)
	defer ticker.Stop()
	for {
		select {
		case <-a.cfg.Lifetime.Done():
			return
		case <-ticker.C:
		}
		a.mu.Lock()
		live := a.gen == gen && a.session != nil
		a.mu.Unlock()
		if !live {
			return
		}
		if !a.now().Before(expiry) {
			a.endSession(gen, EndSessionExpired, CauseSessionExpired, false)
			return
		}
	}
}

// policyRefreshed ends the session and a pending sign-in when the settings now name another provider or client: a
// hand edit on disk ends them as a save in Admin does. Settings that are no longer valid end a pending sign-in, which
// Admin could not show any more. The settings store calls it after each refresh from disk.
func (a *Authority) policyRefreshed() {
	a.mu.Lock()
	policy, err := a.Policy()
	// A sign-in that starts after this policy check must not end with the old session.
	if s := a.session; err == nil && s != nil && (policy.issuer != s.issuer || policy.clientID != s.clientID) {
		finish := a.endSessionLocked(EndConfigChanged, EndConfigChanged, true)
		a.mu.Unlock()
		finish()
		return
	}
	p := a.pending
	ended := p != nil && (err != nil || policy.issuer != p.issuer || policy.clientID != p.clientID) &&
		a.claimFailureLocked(p, EndConfigChanged, signInCancelled)
	a.mu.Unlock()
	if ended {
		a.signInFailed(p, EndConfigChanged, signInCancelled)
	}
}
