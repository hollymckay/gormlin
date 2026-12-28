package sso

import (
	"context"
	"crypto/subtle"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"time"

	"github.com/jeffpierce/gormlin/internal/seam"
)

// pendingSignIn is the one sign-in waiting for its callback. state, nonce and
// verifier are secrets of this attempt and are never logged.
type pendingSignIn struct {
	op                     string
	issuer, clientID       string
	state, nonce, verifier string
	entry                  *providerEntry
	loop                   *loopback // nil until the listener is bound
	ctx                    context.Context
	cancel                 context.CancelCauseFunc
	failure                error // under a.mu; success also cancels ctx
}

// SignIn starts the authorization code + PKCE flow and opens the authorize
// URL in a secure tab. It returns once the tab was asked to open; the
// callback completes the sign-in. One sign-in may be pending at a time. It
// waits as long as the person needs: only the callback, a cancel or Gormlin's
// shutdown ends it.
func (a *Authority) SignIn(ctx context.Context) error {
	a.mu.Lock()
	policy, err := a.Policy()
	if err != nil {
		a.mu.Unlock()
		return err
	}
	if !policy.Configured() {
		a.mu.Unlock()
		return errors.New("sso_not_configured: save an issuer and client ID first")
	}
	p := &pendingSignIn{op: string(seam.NewOpaqueID()), issuer: policy.issuer, clientID: policy.clientID,
		state: randomToken(), nonce: randomToken(), verifier: randomToken()}
	p.ctx, p.cancel = context.WithCancelCause(a.cfg.Lifetime)
	if held := a.pending; held != nil {
		a.mu.Unlock()
		p.cancel(nil)
		a.log.Info("sso: sign-in refused", "op_id", p.op, "cause", "sign_in_pending", "pending_op_id", held.op)
		return errors.New("sign_in_pending: a sign-in is already waiting; cancel it or finish it first")
	}
	a.pending = p
	a.changed()
	a.mu.Unlock()

	entry, err := a.providerFor(ctx, policy.issuer)
	if err != nil {
		a.failSignIn(p, "discovery_failed", err.Error())
		return err
	}
	loop, err := listenLoopback(a.log.With(seam.LogKeyOperationID, p.op))
	if err != nil {
		a.failSignIn(p, "loopback_listen_failed", err.Error())
		return err
	}
	a.mu.Lock()
	if a.pending != p || p.ctx.Err() != nil { // cancelled while discovering
		a.mu.Unlock()
		loop.close(ctx, false)
		a.failSignIn(p, causeText(p.ctx), "the sign-in was cancelled before the tab opened")
		return fmt.Errorf("sign_in_cancelled: %s", causeText(p.ctx))
	}
	p.entry, p.loop = entry, loop
	a.loops[loop] = struct{}{} // its origin is reachable until it closes
	a.mu.Unlock()
	a.log.Info("sso.sign_in.started", "receipt", true, "op_id", p.op, "issuer", p.issuer,
		"authorization_origin", originText(entry.authorization), "redirect_port", loop.port())
	openCtx, cancel := context.WithCancel(ctx)
	stop := context.AfterFunc(p.ctx, func() {
		// Success ends p.ctx too, but the tab still needs to show the result.
		a.mu.Lock()
		stopOpening := a.pending == p || p.failure != nil
		a.mu.Unlock()
		if stopOpening {
			cancel()
		}
	})
	go a.awaitCallback(p)
	if p.ctx.Err() == nil {
		err = a.cfg.Open(openCtx, authorizeURL(entry.authorization, p, loop.redirectURI))
	}
	stop()
	cancel()

	// A remembered account can finish before Open returns. Its result wins even if Open reports cancellation.
	a.mu.Lock()
	var cause, detail string
	if p.ctx.Err() != nil {
		cause, detail = causeText(p.ctx), signInCancelled
	} else if err != nil {
		cause, detail = "secure_tab_open_failed", err.Error()
	}
	ended := cause != "" && a.claimFailureLocked(p, cause, detail)
	failure := p.failure
	a.mu.Unlock()
	if ended {
		a.signInFailed(p, cause, detail)
	}
	return failure
}

func authorizeURL(endpoint string, p *pendingSignIn, redirectURI string) string {
	u, _ := url.Parse(endpoint) // checked by discover
	q := u.Query()
	q.Set("client_id", p.clientID)
	q.Set("response_type", "code")
	q.Set("response_mode", "query")
	q.Set("redirect_uri", redirectURI)
	q.Set("scope", Scopes)
	q.Set("state", p.state)
	q.Set("nonce", p.nonce)
	q.Set("code_challenge", challengeS256(p.verifier))
	q.Set("code_challenge_method", "S256")
	u.RawQuery = q.Encode()
	return u.String()
}

// CancelSignIn ends the pending sign-in, if any, with reason as its cause.
func (a *Authority) CancelSignIn(reason string) {
	a.mu.Lock()
	p := a.pending
	a.mu.Unlock()
	if p != nil {
		a.failSignIn(p, reason, signInCancelled)
	}
}

const signInCancelled = "the pending sign-in was cancelled"

func (a *Authority) awaitCallback(p *pendingSignIn) {
	var cb callback
	select {
	case cb = <-p.loop.callbacks:
	case <-p.loop.overflow:
		a.failSignIn(p, "loopback_stray_requests", fmt.Sprintf("the listener received %d requests that were not the callback", maxStrayRequests))
		return
	case <-p.ctx.Done():
		a.failSignIn(p, causeText(p.ctx), signInCancelled)
		return
	}
	switch {
	case cb.errCode != "":
		detail := "the identity provider refused the sign-in: " + cb.errCode
		if cb.errNumber != "" {
			detail += " (" + cb.errNumber + ")"
		}
		a.failSignIn(p, "authorize_error", detail)
		return
	case subtle.ConstantTimeCompare([]byte(cb.state), []byte(p.state)) != 1:
		a.failSignIn(p, "state_mismatch", "the callback's state is not this sign-in's")
		return
	case cb.code == "":
		a.failSignIn(p, "authorize_no_code", "the callback carried no authorization code")
		return
	}
	ctx, cancel := context.WithTimeout(p.ctx, tokenCallBound)
	defer cancel()
	started := a.now()
	tokens, err := postToken(ctx, a.http, p.entry.token, url.Values{"grant_type": {"authorization_code"}, "code": {cb.code},
		"redirect_uri": {p.loop.redirectURI}, "client_id": {p.clientID}, "code_verifier": {p.verifier}})
	if err != nil {
		a.failSignIn(p, "token_exchange_failed", err.Error())
		return
	}
	now := a.now()
	claims, err := verifyIDToken(ctx, p.entry.keys, tokens.IDToken, verifyParams{issuer: p.issuer, clientID: p.clientID,
		nonce: p.nonce, requireNonce: true, now: now})
	if err != nil {
		a.failSignIn(p, causeOf(err), err.Error())
		return
	}
	s := &session{issuer: p.issuer, clientID: p.clientID, sub: claims.Subject, claims: claims, subject: subjectRef(claims),
		accessToken: tokens.AccessToken, accessExpiry: tokens.expiresAt(now), refreshToken: tokens.RefreshToken, nonce: p.nonce}
	a.mu.Lock()
	if a.pending != p {
		a.mu.Unlock()
		return // cancelled while exchanging; failSignIn already reported it
	}
	if p.ctx.Err() != nil {
		cause := causeText(p.ctx)
		a.claimFailureLocked(p, cause, signInCancelled)
		a.mu.Unlock()
		a.signInFailed(p, cause, signInCancelled)
		return
	}
	a.pending = nil
	gen := a.installLocked(s)
	a.mu.Unlock()
	a.seal(s, gen)
	p.loop.finish("Signed in. You can close this tab.")
	a.log.Info("sso.sign_in.completed", "receipt", true, "op_id", p.op, "subject", s.subject, "roles", claims.Roles,
		"refresh_token", s.refreshToken != "", "expires_at", claims.Expiry.UTC().Format(time.RFC3339),
		"exchange_ms", a.now().Sub(started).Milliseconds())
	p.cancel(nil)
	a.closeLoop(p.loop)
}

// failSignIn ends p with cause, unless it has already ended.
func (a *Authority) failSignIn(p *pendingSignIn, cause, detail string) {
	a.mu.Lock()
	claimed := a.claimFailureLocked(p, cause, detail)
	a.mu.Unlock()
	if claimed {
		a.signInFailed(p, cause, detail)
	}
}

// claimFailureLocked decides that p ends with cause. A sign-in ends once: the
// callback installs its session only while p is still pending, under the same
// lock. The caller that gets true calls signInFailed after it has unlocked.
func (a *Authority) claimFailureLocked(p *pendingSignIn, cause, detail string) bool {
	if p == nil || a.pending != p {
		return false
	}
	a.pending = nil
	a.cause = cause + ": " + detail
	p.failure = errors.New(a.cause)
	a.changed()
	return true
}

// signInFailed reports a claimed failure, shows it on the tab, and closes the
// listener after the tab has loaded the result.
func (a *Authority) signInFailed(p *pendingSignIn, cause, detail string) {
	p.cancel(errors.New(cause))
	loop := p.loop
	a.log.Warn("sso.sign_in.failed", "effect", "the sign-in did not complete; the tab shows the failure and no session was started", "receipt", true, "op_id", p.op, "cause", cause, "detail", detail)
	if loop != nil {
		loop.finish("Sign-in failed: " + cause + ". Start again from Gormlin Admin, Secure browsing.")
		go a.closeLoop(loop)
	}
}

// closeLoop closes the listener once the tab has loaded the result page, then
// withdraws its origin from the reach gate.
func (a *Authority) closeLoop(l *loopback) {
	l.close(a.cfg.Lifetime, true)
	a.mu.Lock()
	delete(a.loops, l)
	a.mu.Unlock()
	a.log.Debug("sso: loopback closed", "port", l.port())
}

func causeText(ctx context.Context) string {
	if cause := context.Cause(ctx); cause != nil && !errors.Is(cause, context.Canceled) {
		return strings.TrimSpace(cause.Error())
	}
	return "cancelled"
}
