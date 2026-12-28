package siwc

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"
)

const resource = "https://api.openai.com/v1"
const issuer = "https://auth.openai.com"
const callbackPath = "/auth/callback"

type client struct {
	http                   *http.Client
	authorize, token, jwks string
}

var defaultClient = client{
	http: &http.Client{Timeout: 15 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}},
	authorize: issuer + "/api/accounts/authorize",
	token:     issuer + "/api/accounts/oauth/token",
	jwks:      issuer + "/.well-known/jwks.json",
}

type tokenReply struct {
	AccessToken  string `json:"access_token"`
	RefreshToken string `json:"refresh_token"`
	IDToken      string `json:"id_token"`
	TokenType    string `json:"token_type"`
	Scope        string `json:"scope"`
	ExpiresIn    int64  `json:"expires_in"`
	Error        string `json:"error"`
}

func random() (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}

func (c client) signIn(ctx context.Context, hostID string, prior *Session, open func(string) error) (Session, error) {
	if hostID == "" || open == nil {
		return Session{}, errors.New("siwc: host ID and browser opener required")
	}
	if prior != nil && (prior.ClientID == "" || prior.Subject == "") {
		return Session{}, errors.New("siwc: prior registration is incomplete")
	}
	state, err := random()
	if err != nil {
		return Session{}, err
	}
	nonce, err := random()
	if err != nil {
		return Session{}, err
	}
	verifier, err := random()
	if err != nil {
		return Session{}, err
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return Session{}, fmt.Errorf("siwc: loopback listen: %w", err)
	}
	defer listener.Close()
	callback := "http://" + listener.Addr().String() + callbackPath
	result := make(chan url.Values, 1)
	mux := http.NewServeMux()
	mux.HandleFunc(callbackPath, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		if r.Method != "GET" || r.Host != listener.Addr().String() || r.URL.Path != callbackPath {
			http.Error(w, "Invalid callback", http.StatusBadRequest)
			return
		}
		if r.URL.Query().Get("state") != state || len(r.URL.Query()["state"]) != 1 {
			http.Error(w, "Invalid state", http.StatusBadRequest)
			return
		}
		select {
		case result <- r.URL.Query():
			io.WriteString(w, "You may return to Gormlin.")
		default:
			http.Error(w, "Authorization attempt already completed", http.StatusConflict)
		}
	})
	server := &http.Server{Handler: mux, ReadHeaderTimeout: 5 * time.Second}
	defer server.Close()
	go server.Serve(listener)
	id := "dynamic_agent_client"
	if prior != nil {
		id = prior.ClientID
	}
	challenge := sha256.Sum256([]byte(verifier))
	q := url.Values{
		"client_id": {id}, "ext_agent_host_id": {hostID}, "response_type": {"code"},
		"redirect_uri": {callback}, "scope": {"openid profile email offline_access resource.invoke chatgpt.tokens.use.direct"},
		"resource": {resource}, "state": {state}, "nonce": {nonce},
		"code_challenge_method": {"S256"}, "code_challenge": {base64.RawURLEncoding.EncodeToString(challenge[:])},
	}
	if prior == nil {
		q.Set("agent_name_hint", "Gormlin")
	} else if prior.IDToken != "" {
		q.Set("id_token_hint", prior.IDToken)
	}
	if err := open(c.authorize + "?" + q.Encode()); err != nil {
		return Session{}, ErrBrowser
	}
	// No clock runs while a person signs in: some people need a long time to type a
	// password and a code. The wait ends with the callback or when ctx is cancelled.
	var cb url.Values
	select {
	case cb = <-result:
	case <-ctx.Done():
		return Session{}, context.Cause(ctx)
	}
	if x := cb.Get("iss"); len(cb["iss"]) > 1 || x != "" && x != issuer {
		return Session{}, errors.New("siwc: callback issuer mismatch")
	}
	if e := cb.Get("error"); e != "" {
		return Session{}, fmt.Errorf("%w (%s)", ErrDenied, safeCode(e))
	}
	if cb.Get("code") == "" || len(cb["code"]) != 1 {
		return Session{}, errors.New("siwc: callback missing code")
	}
	issued := cb.Get("client_id")
	if prior == nil {
		if issued == "" || issued == id || len(cb["client_id"]) != 1 {
			return Session{}, errors.New("siwc: registration missing issued client ID")
		}
	} else {
		if len(cb["client_id"]) > 1 || issued != "" && issued != id {
			return Session{}, errors.New("siwc: registration client changed")
		}
		issued = id
	}
	form := url.Values{"grant_type": {"authorization_code"}, "client_id": {issued}, "code": {cb.Get("code")},
		"code_verifier": {verifier}, "redirect_uri": {callback}, "resource": {resource}}
	t, err := c.exchange(ctx, form)
	if err != nil {
		return Session{}, errors.Join(ErrExchange, err)
	}
	subject, err := c.verifyID(ctx, t.IDToken, issued, nonce)
	if err != nil {
		return Session{}, errors.Join(ErrIdentity, err)
	}
	if prior != nil && subject != prior.Subject {
		return Session{}, ErrIdentity
	}
	return session(t, issued, subject, nil), nil
}

func (c client) refresh(ctx context.Context, prior Session) (Session, error) {
	if prior.ClientID == "" || prior.Subject == "" || prior.RefreshToken == "" {
		return Session{}, errors.New("siwc: complete prior session required")
	}
	form := url.Values{"grant_type": {"refresh_token"}, "client_id": {prior.ClientID},
		"refresh_token": {prior.RefreshToken}, "resource": {resource}}
	t, err := c.exchange(ctx, form)
	if err != nil {
		return Session{}, err
	}
	if t.IDToken != "" {
		sub, e := c.verifyID(ctx, t.IDToken, prior.ClientID, "")
		if e != nil {
			return Session{}, e
		}
		if sub != prior.Subject {
			return Session{}, errors.New("siwc: refreshed account identity changed")
		}
	} else {
		t.IDToken = prior.IDToken
	}
	if t.RefreshToken == "" {
		return Session{}, errors.New("siwc: refresh response missing rotating token")
	}
	return session(t, prior.ClientID, prior.Subject, &prior), nil
}

func session(t tokenReply, id, subject string, prior *Session) Session {
	scopes := strings.Fields(t.Scope)
	if t.Scope == "" && prior != nil {
		scopes = prior.Scopes
	}
	return Session{AccessToken: t.AccessToken, RefreshToken: t.RefreshToken, ClientID: id,
		Subject: subject, ExpiresAt: time.Now().Add(time.Duration(t.ExpiresIn) * time.Second),
		IDToken: t.IDToken, Scopes: scopes}
}

func safeCode(s string) string {
	if len(s) > 80 {
		return "invalid_error_code"
	}
	for _, r := range s {
		if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '_' || r == '-') {
			return "invalid_error_code"
		}
	}
	return s
}

func (c client) exchange(ctx context.Context, form url.Values) (tokenReply, error) {
	req, err := http.NewRequestWithContext(ctx, "POST", c.token, strings.NewReader(form.Encode()))
	if err != nil {
		return tokenReply{}, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := c.http.Do(req)
	if err != nil {
		return tokenReply{}, fmt.Errorf("siwc: token exchange: %w", err)
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	if err != nil {
		return tokenReply{}, fmt.Errorf("siwc: token response: %w", err)
	}
	var t tokenReply
	if err := json.Unmarshal(b, &t); err != nil {
		return tokenReply{}, errors.New("siwc: malformed token response")
	}
	if resp.StatusCode != 200 {
		switch t.Error {
		case "invalid_grant", "invalid_refresh_token", "token_expired", "refresh_token_expired", "refresh_token_invalidated", "refresh_token_reused":
			return tokenReply{}, ErrReauthorize
		}
		return tokenReply{}, fmt.Errorf("siwc: token endpoint HTTP %d (%s)", resp.StatusCode, safeCode(t.Error))
	}
	if t.AccessToken == "" || t.RefreshToken == "" || t.TokenType != "Bearer" || t.ExpiresIn <= 0 {
		return tokenReply{}, errors.New("siwc: incomplete token response")
	}
	return t, nil
}
