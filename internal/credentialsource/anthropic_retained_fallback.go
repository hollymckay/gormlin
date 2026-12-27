package credentialsource

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"time"

	"github.com/jeffpierce/gormlin/internal/credentialauthority"
)

// latestSessionOwner is a session owner that can return the session it kept
// most recently for a sign-in, whatever external record it was derived from.
type latestSessionOwner interface {
	LoadLatest(credentialauthority.OAuthCoordinate) ([]byte, [32]byte, error)
}

// retainedClaudeSession answers a request when the external sign-in holds no
// usable record. The external store is shared with another application, and
// that application blanks its record when its own refresh is refused, which
// happens after this host refreshed the shared session for itself. The
// session this host kept is then still good, so the request uses it, and
// refreshes it when it is near expiry, instead of failing every request until
// a person signs in again. With nothing kept the answer is no record, as
// before. A new external sign-in is selected on the next observation.
func retainedClaudeSession(ctx context.Context, store signInStore, now time.Time, skew time.Duration, refresh claudeRefresher) (string, AnthropicSignInCause, string) {
	unlock := lockSignInLocator(store.Locator())
	defer unlock()
	if ctx.Err() != nil {
		return "", AnthropicSignInCancelled, ""
	}
	target := oauthTarget(ctx, store)
	owner, ok := target.store.(latestSessionOwner)
	if !ok {
		return "", AnthropicSignInNoRecord, ""
	}
	retained, baseline, err := owner.LoadLatest(target.coordinate)
	defer clear(retained)
	var kept anthropicSignInDocument
	if err != nil || len(retained) == 0 || json.Unmarshal(retained, &kept) != nil || kept.OAuth == nil || kept.OAuth.AccessToken == "" {
		return "", AnthropicSignInNoRecord, ""
	}
	logger, sourceID := credentialReadLogTarget(ctx)
	infoTransition(logger, "signin-sync:"+sourceID, "external_record_blank", "Claude Code's saved sign-in is blank; using the session Gormlin kept",
		"module", "credential", "source_id", sourceID, "account_id", target.coordinate.AccountID,
		"effect", "requests continue on the kept session while it can be refreshed; a new Claude Code sign-in is selected on the next use")
	if time.UnixMilli(kept.OAuth.ExpiresAt).After(now.Add(skew)) {
		return kept.OAuth.AccessToken, "", ""
	}
	if kept.OAuth.RefreshToken == "" {
		if token := validClaudeToken(retained, now); token != "" {
			warnKeptSessionEnds(logger, sourceID, "refresh_token_unavailable", kept.OAuth.ExpiresAt)
			return token, "", ""
		}
		return "", AnthropicSignInRefreshFailed, "refresh_token_unavailable"
	}
	updated, token, _, refreshErr := refresh(ctx, retained, kept.OAuth)
	if refreshErr != nil {
		if ctx.Err() != nil {
			return "", AnthropicSignInCancelled, ""
		}
		diagnostic := "refresh_failed"
		var oauthErr *oauthRefreshError
		if errors.As(refreshErr, &oauthErr) {
			diagnostic = oauthErr.diagnostic()
		}
		if token := validClaudeToken(retained, now); token != "" {
			if oauthErr.refusedForGood() {
				warnKeptSessionEnds(logger, sourceID, diagnostic, kept.OAuth.ExpiresAt)
			} else {
				logger.Debug("Claude session refresh failed; the kept session still works", "module", "credential", "source_id", sourceID,
					"cause", diagnostic, "effect", "the request uses the kept session and the next one tries the refresh again")
			}
			return token, "", ""
		}
		warnTransition(logger, "signin-refresh:"+sourceID, diagnostic, "Claude session refresh failed",
			"module", "credential", "source_id", sourceID, "cause", diagnostic, "effect", "the kept session can no longer be refreshed; sign in to Claude Code again")
		return "", AnthropicSignInRefreshFailed, diagnostic
	}
	defer clear(updated)
	// Kept under the same baseline before cancellation is considered, as a
	// refresh from a present external record is.
	_ = target.store.Retain(target.coordinate, baseline, updated)
	noteRecovered(logger, "signin-refresh:"+sourceID, "Claude session refresh recovered", "module", "credential", "source_id", sourceID)
	logger.Info("Claude refreshed session retained by Gormlin", "module", "credential", "source_id", sourceID, "account_id", target.coordinate.AccountID, "external_store_written", false)
	if ctx.Err() != nil {
		return "", AnthropicSignInCancelled, ""
	}
	return token, "", ""
}

// refusedForGood reports a refresh whose answer names the grant or session as
// refused, which another try does not change. The status alone does not say so:
// a 400 or 401 can also be about the request or the client. The names are the
// ones the ChatGPT sign-in reads the same way (siwc/oauth.go).
func (e *oauthRefreshError) refusedForGood() bool {
	if e == nil {
		return false
	}
	return refusalCode(e.code)
}

// refusalCode says a refresh answer names the grant or session as refused.
func refusalCode(code string) bool {
	switch code {
	case "invalid_grant", "invalid_refresh_token", "token_expired", "refresh_token_expired", "refresh_token_invalidated", "refresh_token_reused":
		return true
	}
	return false
}

// warnKeptSessionEnds says once that the kept session still works but cannot be
// renewed, while there is time to sign in. Its cause differs from the one
// reported when the access has ended, so that failure still warns.
func warnKeptSessionEnds(logger *slog.Logger, sourceID, diagnostic string, expiresAt int64) {
	ends := time.UnixMilli(expiresAt).Format("2006-01-02 15:04 MST")
	warnTransition(logger, "signin-refresh:"+sourceID, "still_usable:"+diagnostic, "The Claude session Gormlin kept cannot be renewed; sign in to Claude Code again",
		"module", "credential", "source_id", sourceID, "cause", "it cannot be renewed ("+diagnostic+"); sign in to Claude Code again before "+ends,
		"effect", "requests continue on the kept session until it ends, then fail until Claude Code is signed in again")
}
