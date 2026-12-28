package siwc

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"strings"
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

// Email is the address in the session's verified ID token, empty when it names none.
// It is a label for the person: a ChatGPT account keeps its user ID when it changes.
func (s Session) Email() string {
	parts := strings.Split(s.IDToken, ".")
	if len(parts) != 3 {
		return ""
	}
	var claims struct {
		Email string `json:"email"`
	}
	payload, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil || json.Unmarshal(payload, &claims) != nil {
		return ""
	}
	return claims.Email
}

var (
	ErrBrowser  = errors.New("siwc: browser opener failed")
	ErrDenied   = errors.New("siwc: authorization denied")
	ErrExchange = errors.New("siwc: code exchange failed")
	ErrIdentity = errors.New("siwc: identity verification failed")
)

var ErrReauthorize = errors.New("siwc: refresh grant is unusable; sign in again")

// SignIn performs one loopback authorization attempt. It waits for the person as
// long as ctx lives; the caller bounds how many attempts wait at once. Every attempt
// is a new registration: an old one can be dead at OpenAI after the person changed
// their email, and naming it would then refuse the sign-in that repairs the account.
func SignIn(ctx context.Context, hostID string, open func(string) error) (Session, error) {
	return defaultClient.signIn(ctx, hostID, open)
}

// Refresh exchanges the current rotating refresh token. The caller must
// serialize this operation per registration, including across processes.
func Refresh(ctx context.Context, prior Session) (Session, error) {
	return defaultClient.refresh(ctx, prior)
}
