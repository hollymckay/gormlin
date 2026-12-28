package sso

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"time"
)

const (
	refreshLead     = 5 * time.Minute
	refreshRetry    = 30 * time.Second
	restoreAttempts = 5
	tokenCallBound  = 60 * time.Second
)

// session is the signed-in identity. Tokens live only here, in memory; the
// refresh token is also sealed in the vault.
type session struct {
	issuer, clientID string
	sub              string
	claims           idClaims // verified; zero while restoring
	subject          string   // subjectRef, for logs
	accessToken      string
	accessExpiry     time.Time
	refreshToken     string
	nonce            string // the sign-in nonce a refreshed ID token may repeat
}

// refreshAt is when to refresh: before the earlier of the ID and access token
// expiries, by refreshLead or half the remaining time, whichever is shorter.
func (s *session) refreshAt(now time.Time) time.Time {
	expiry := s.claims.Expiry
	if s.accessExpiry.Before(expiry) {
		expiry = s.accessExpiry
	}
	lead := refreshLead
	if half := expiry.Sub(now) / 2; half < lead {
		lead = half
	}
	return expiry.Add(-lead)
}

// sealedSession is the vault's plaintext: what a restart needs to refresh.
type sealedSession struct {
	Version      int    `json:"v"`
	Issuer       string `json:"issuer"`
	ClientID     string `json:"client_id"`
	Sub          string `json:"sub"`
	Nonce        string `json:"nonce"`
	RefreshToken string `json:"refresh_token"`
}

// install makes s the session and schedules its refresh. Callers hold mu.
func (a *Authority) installLocked(s *session) uint64 {
	a.stopTimerLocked()
	a.session, a.restoring, a.cause = s, false, ""
	a.gen++
	a.changed()
	gen := a.gen
	// The floor stops a refresh loop when the provider's clock runs behind ours.
	delay := max(s.refreshAt(a.now()).Sub(a.now()), refreshRetry)
	a.timer = time.AfterFunc(delay, func() { a.refresh(gen) })
	a.armExpiryLocked(gen, s.claims.Expiry)
	return gen
}

func (a *Authority) stopTimerLocked() {
	if a.timer != nil {
		a.timer.Stop()
		a.timer = nil
	}
	if a.expiryTimer != nil {
		a.expiryTimer.Stop()
		a.expiryTimer = nil
	}
}

// redeemRefresh trades the refresh token for new tokens and verifies the new
// ID token against the same issuer, client and subject.
func (a *Authority) redeemRefresh(ctx context.Context, s session) (*session, error) {
	ctx, cancel := context.WithTimeout(ctx, tokenCallBound)
	defer cancel()
	entry, err := a.providerFor(ctx, s.issuer)
	if err != nil {
		return nil, &EndpointError{Transport: err.Error()}
	}
	tokens, err := postToken(ctx, a.http, entry.token, url.Values{"grant_type": {"refresh_token"},
		"refresh_token": {s.refreshToken}, "client_id": {s.clientID}, "scope": {Scopes}})
	if err != nil {
		return nil, err
	}
	if tokens.IDToken == "" {
		return nil, &TokenError{Cause: "refresh_no_id_token", Detail: "the refresh response carried no ID token, so the roles cannot be renewed"}
	}
	now := a.now()
	claims, err := verifyIDToken(ctx, entry.keys, tokens.IDToken, verifyParams{issuer: s.issuer, clientID: s.clientID, nonce: s.nonce, subject: s.sub, now: now})
	if err != nil {
		return nil, err
	}
	next := &session{issuer: s.issuer, clientID: s.clientID, sub: claims.Subject, claims: claims, subject: subjectRef(claims),
		accessToken: tokens.AccessToken, accessExpiry: tokens.expiresAt(now), refreshToken: tokens.RefreshToken, nonce: s.nonce}
	if next.refreshToken == "" {
		next.refreshToken = s.refreshToken
	}
	return next, nil
}

// refresh renews the session at gen. A transient failure retries while the
// session is still valid; any other failure signs out with the cause.
func (a *Authority) refresh(gen uint64) {
	a.mu.Lock()
	if a.session == nil || a.gen != gen || a.cfg.Lifetime.Err() != nil {
		a.mu.Unlock()
		return
	}
	current := *a.session
	a.mu.Unlock()
	if policy, err := a.Policy(); err != nil || policy.issuer != current.issuer || policy.clientID != current.clientID {
		a.endSession(gen, EndConfigChanged, "config_changed", true)
		return
	}
	started := a.now()
	next, err := a.redeemRefresh(a.cfg.Lifetime, current)
	if err != nil {
		retry := isTransient(err) && a.now().Add(refreshRetry).Before(current.claims.Expiry)
		a.log.Log(context.Background(), refreshLevel(retry), "sso.refresh.failed", "receipt", true, "effect", refreshEffect(retry), "subject", current.subject, "cause", causeOf(err),
			"retry", retry, "expires_at", current.claims.Expiry.UTC().Format(time.RFC3339), "duration_ms", a.now().Sub(started).Milliseconds())
		if retry {
			a.mu.Lock()
			if a.gen == gen {
				a.timer = time.AfterFunc(refreshRetry, func() { a.refresh(gen) })
			}
			a.mu.Unlock()
			return
		}
		end := EndRefreshFailed // transient, and no time was left to retry
		if !isTransient(err) {
			end = EndRefreshRefused
		}
		a.endSession(gen, end, "refresh_failed: "+err.Error(), !isTransient(err))
		return
	}
	a.mu.Lock()
	if a.gen != gen {
		a.mu.Unlock()
		return
	}
	nextGen := a.installLocked(next)
	a.mu.Unlock()
	a.seal(next, nextGen)
	a.log.Info("sso.refresh.completed", "receipt", true, "subject", next.subject, "roles", next.claims.Roles,
		"expires_at", next.claims.Expiry.UTC().Format(time.RFC3339), "duration_ms", a.now().Sub(started).Milliseconds())
}

// endSession signs the session at gen out. end is the typed cause the session end reports; cause is the
// authority's own, shown in View. removeSealed also deletes the sealed refresh token (a transient failure keeps it
// for a restart).
func (a *Authority) endSession(gen uint64, end, cause string, removeSealed bool) {
	a.mu.Lock()
	if a.gen != gen || a.session == nil {
		a.mu.Unlock()
		return
	}
	finish := a.endSessionLocked(end, cause, removeSealed)
	a.mu.Unlock()
	finish()
}

// endSessionLocked publishes the end of the current session. The caller must
// release a.mu before running the returned work, which calls the browser and the vault.
func (a *Authority) endSessionLocked(end, cause string, removeSealed bool) func() {
	subject := a.session.subject
	a.stopTimerLocked()
	a.session, a.cause = nil, cause
	a.gen++
	a.changed()
	// The browser retires every secure tab with the session, the tab of a sign-in under way included, so that
	// sign-in ends here too. Under this lock it either has replaced the session already or never will.
	pending := a.pending
	ended := a.claimFailureLocked(pending, cause, signInCancelled)
	return func() {
		if ended {
			a.signInFailed(pending, cause, signInCancelled)
		}
		a.sessionEnding(end) // before the vault: the browser hides first
		removed := false
		if removeSealed {
			removed = a.unseal(end) == nil && a.cfg.Vault != nil
		}
		a.sessionEnded(SessionEnd{Cause: end, Subject: subject, SealedRemoved: removed})
	}
}

// SignOut clears the session, any pending sign-in and the sealed state.
func (a *Authority) SignOut(_ context.Context, reason string) {
	a.CancelSignIn(reason)
	a.mu.Lock()
	subject := ""
	if a.session != nil {
		subject = a.session.subject
	}
	a.stopTimerLocked()
	a.session, a.restoring = nil, false
	a.changed()
	if reason != "operator" {
		a.cause = reason
	} else {
		a.cause = ""
	}
	a.gen++
	a.mu.Unlock()
	a.sessionEnding(endCause(reason)) // before the vault: the browser hides first
	removed := a.cfg.Vault != nil
	if err := a.unseal(reason); err != nil {
		removed = false
		a.setCause("sealed_session_not_removed: " + err.Error() + "; sign out again to retry")
	}
	a.sessionEnded(SessionEnd{Cause: endCause(reason), Operator: reason == EndOperator, Subject: subject, SealedRemoved: removed})
}

// Start restores a sealed session by refreshing it. Until that completes the
// authority is restoring, which the reach gate treats as signed out.
func (a *Authority) Start() {
	if a.cfg.Vault == nil {
		return
	}
	plain, err := a.cfg.Vault.Read()
	if errors.Is(err, os.ErrNotExist) {
		a.log.Debug("sso: no sealed session")
		return
	}
	var sealed sealedSession
	if err == nil && (json.Unmarshal(plain, &sealed) != nil || sealed.Version != 1 || sealed.RefreshToken == "") {
		err = fmt.Errorf("sealed session has an unknown shape")
	}
	if err != nil {
		a.setCause("restore_failed: " + err.Error())
		a.log.Log(context.Background(), refreshLevel(false), "sso.refresh.failed", "receipt", true, "effect", refreshEffect(false), "restore", true, "cause", "sealed_session_unreadable", "error", err.Error())
		a.sessionEnding(EndSealedSessionUnreadable)
		removed := a.unseal(EndSealedSessionUnreadable) == nil
		// What the sealed sign-in opened in an earlier run (the secure cookie jar) ends with it.
		a.sessionEnded(SessionEnd{Cause: EndSealedSessionUnreadable, SealedRemoved: removed})
		return
	}
	if policy, perr := a.Policy(); perr != nil || policy.issuer != sealed.Issuer || policy.clientID != sealed.ClientID {
		a.setCause("restore_failed: config_changed")
		a.log.Info("sso.refresh.failed", "receipt", true, "restore", true, "cause", "config_changed")
		a.sessionEnding(EndConfigChanged)
		removed := a.unseal(EndConfigChanged) == nil
		a.sessionEnded(SessionEnd{Cause: EndConfigChanged, SealedRemoved: removed})
		return
	}
	a.mu.Lock()
	a.restoring = true
	a.changed()
	gen := a.gen
	a.mu.Unlock()
	go a.restore(gen, session{issuer: sealed.Issuer, clientID: sealed.ClientID, sub: sealed.Sub, nonce: sealed.Nonce, refreshToken: sealed.RefreshToken}, 1)
}

func (a *Authority) restore(gen uint64, sealed session, attempt int) {
	if a.cfg.Lifetime.Err() != nil {
		return
	}
	started := a.now()
	next, err := a.redeemRefresh(a.cfg.Lifetime, sealed)
	a.mu.Lock()
	if a.gen != gen || !a.restoring { // a sign-in or sign-out replaced the restore
		a.mu.Unlock()
		return
	}
	if err != nil {
		retry := isTransient(err) && attempt < restoreAttempts
		if retry {
			a.timer = time.AfterFunc(refreshRetry, func() { a.restore(gen, sealed, attempt+1) })
		} else {
			a.restoring, a.cause = false, "restore_failed: "+err.Error()
			a.changed()
		}
		a.mu.Unlock()
		a.log.Log(context.Background(), refreshLevel(retry), "sso.refresh.failed", "receipt", true, "effect", refreshEffect(retry), "restore", true, "attempt", attempt, "retry", retry,
			"cause", causeOf(err), "duration_ms", a.now().Sub(started).Milliseconds())
		if !retry && !isTransient(err) {
			// The provider refused the sealed grant (revoked or expired): what it signed in is ended too.
			a.sessionEnding(EndRestoreRefused)
			removed := a.unseal(EndRestoreRefused) == nil
			a.sessionEnded(SessionEnd{Cause: EndRestoreRefused, SealedRemoved: removed})
		}
		return
	}
	nextGen := a.installLocked(next)
	a.mu.Unlock()
	a.seal(next, nextGen)
	a.log.Info("sso.refresh.completed", "receipt", true, "restore", true, "subject", next.subject, "roles", next.claims.Roles,
		"expires_at", next.claims.Expiry.UTC().Format(time.RFC3339), "duration_ms", a.now().Sub(started).Milliseconds())
}

func (a *Authority) setCause(cause string) {
	a.mu.Lock()
	a.cause = cause
	a.changed()
	a.mu.Unlock()
}
