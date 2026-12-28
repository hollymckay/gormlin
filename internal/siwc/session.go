package siwc

import (
	"context"
	"errors"
	"time"
)

// Session is one issued client registration and its current token set.
// The caller owns protected, atomic persistence and serialized refresh.
type Session struct {
	AccessToken  string    `json:"access_token"`
	RefreshToken string    `json:"refresh_token"`
	ClientID     string    `json:"client_id"`
	Subject      string    `json:"subject"`
	ExpiresAt    time.Time `json:"expires_at"`
	IDToken      string    `json:"id_token"`
	Scopes       []string  `json:"scopes"`
}

const directScope = "chatgpt.tokens.use.direct"

func (s Session) CanUseDirect() bool {
	for _, scope := range s.Scopes {
		if scope == directScope {
			return true
		}
	}
	return false
}

var (
	ErrBrowser  = errors.New("siwc: browser opener failed")
	ErrDenied   = errors.New("siwc: authorization denied")
	ErrExchange = errors.New("siwc: code exchange failed")
	ErrIdentity = errors.New("siwc: identity verification failed")
)

var ErrReauthorize = errors.New("siwc: refresh grant is unusable; sign in again")

// SignIn performs one loopback authorization attempt. It waits for the person as
// long as ctx lives; the caller bounds how many attempts wait at once.
func SignIn(ctx context.Context, hostID string, prior *Session, open func(string) error) (Session, error) {
	return defaultClient.signIn(ctx, hostID, prior, open)
}

// Refresh exchanges the current rotating refresh token. The caller must
// serialize this operation per registration, including across processes.
func Refresh(ctx context.Context, prior Session) (Session, error) {
	return defaultClient.refresh(ctx, prior)
}
