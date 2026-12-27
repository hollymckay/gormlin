package credentialsource

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jeffpierce/gormlin/internal/credentialauthority"
	"github.com/jeffpierce/gormlin/internal/diag"
)

type keptSession struct{ data []byte }

func (keptSession) Load(credentialauthority.OAuthCoordinate, [32]byte) ([]byte, error) {
	return nil, errors.New("not used")
}
func (keptSession) Retain(credentialauthority.OAuthCoordinate, [32]byte, []byte) error { return nil }
func (k keptSession) LoadLatest(credentialauthority.OAuthCoordinate) ([]byte, [32]byte, error) {
	return bytes.Clone(k.data), [32]byte{1}, nil
}

// A blank Claude Code sign-in with a usable kept session is handled without the
// person: INFO. It warns only when the kept session can no longer be used.
func TestBlankSignInWarnsOnlyWhenTheKeptSessionIsUnusable(t *testing.T) {
	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	refused := func(context.Context, []byte, *anthropicSignInDocumentOAuth) ([]byte, string, int64, error) {
		return nil, "", 0, errors.New("refused")
	}
	observe := func(name string, expires time.Time) (AnthropicSignInCause, string) {
		data, err := json.Marshal(map[string]any{"claudeAiOauth": map[string]any{
			"accessToken": "fixture-access", "refreshToken": "fixture-refresh", "expiresAt": expires.UnixMilli()}})
		if err != nil {
			t.Fatal(err)
		}
		var out bytes.Buffer
		sourceID := t.Name() + name
		ctx := withCredentialReadLogContext(context.Background(), slog.New(slog.NewTextHandler(&out, nil)), sourceID)
		ctx = withOAuthRetention(ctx, keptSession{data}, sourceID, "acct", false)
		store := newFileSignInStore(filepath.Join(t.TempDir(), ".credentials.json"))
		_, cause, _ := retainedClaudeSession(ctx, store, now, time.Minute, refused)
		return cause, out.String()
	}
	if cause, log := observe("usable", now.Add(time.Hour)); cause != "" || strings.Contains(log, "level=WARN") ||
		!strings.Contains(log, "level=INFO msg=\"Claude Code's saved sign-in is blank; using the session Gormlin kept\"") {
		t.Fatalf("usable kept session: cause=%q log:\n%s", cause, log)
	}
	if cause, log := observe("expired", now.Add(-time.Hour)); cause != AnthropicSignInRefreshFailed ||
		!strings.Contains(log, "level=WARN msg=\"Claude session refresh failed\"") {
		t.Fatalf("unusable kept session: cause=%q log:\n%s", cause, log)
	}
}

// A kept session whose renewal the provider refused for good still answers, so
// the person is told once, before it ends, and again when it has ended. A
// refresh that may work on the next try, or a 400 or 401 that does not name the
// grant or session, warns of nothing.
func TestKeptSessionThatCannotBeRenewedWarnsOnceBeforeItEnds(t *testing.T) {
	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	data, err := json.Marshal(map[string]any{"claudeAiOauth": map[string]any{
		"accessToken": "kept", "refreshToken": "old", "expiresAt": now.Add(30 * time.Second).UnixMilli()}})
	if err != nil {
		t.Fatal(err)
	}
	observe := func(name string, at time.Time, failure *oauthRefreshError) (string, string) {
		var out bytes.Buffer
		sourceID := t.Name() + name
		ctx := withCredentialReadLogContext(context.Background(), slog.New(slog.NewTextHandler(&out, nil)), sourceID)
		ctx = withOAuthRetention(ctx, keptSession{data}, sourceID, "acct", false)
		store := newFileSignInStore(filepath.Join(t.TempDir(), ".credentials.json"))
		token, _, _ := retainedClaudeSession(ctx, store, at, time.Minute,
			func(context.Context, []byte, *anthropicSignInDocumentOAuth) ([]byte, string, int64, error) {
				return nil, "", 0, failure
			})
		return token, out.String()
	}
	refused := &oauthRefreshError{status: 400, code: "invalid_grant"}
	if token, log := observe("refused", now, refused); token != "kept" || strings.Count(log, "level=WARN") != 1 ||
		!strings.Contains(log, "sign in to Claude Code again before ") {
		t.Fatalf("a refused renewal must warn while the access works: token=%q log:\n%s", token, log)
	}
	if token, log := observe("refused", now, refused); token != "kept" || strings.Contains(log, "level=WARN") {
		t.Fatalf("the same refusal must warn once: token=%q log:\n%s", token, log)
	}
	if token, log := observe("refused", now.Add(time.Minute), refused); token != "" || !strings.Contains(log, "level=WARN") {
		t.Fatalf("the end of the session must still warn: token=%q log:\n%s", token, log)
	}
	for _, passing := range []*oauthRefreshError{{status: 503, code: "refresh_failed"}, {status: 429, code: "refresh_failed"}, {code: "refresh_outcome_unconfirmed"},
		{status: 400, code: "invalid_request"}, {status: 400, code: "refresh_failed"}, {status: 401, code: "invalid_client"}, {status: 401, code: "refresh_failed"}} {
		if token, log := observe(passing.diagnostic(), now, passing); token != "kept" || strings.Contains(log, "level=WARN") {
			t.Fatalf("%s may pass and must stay quiet: token=%q log:\n%s", passing.diagnostic(), token, log)
		}
	}
}

// At the default level the log file says once that the kept session is in use,
// and warns early when that session has nothing to be renewed with.
func TestKeptSessionInUseReachesTheLogFileOnce(t *testing.T) {
	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	data, err := json.Marshal(map[string]any{"claudeAiOauth": map[string]any{
		"accessToken": "kept", "expiresAt": now.Add(30 * time.Second).UnixMilli()}})
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "diag.jsonl")
	sink, err := diag.NewFileSink(path, diag.DefaultLogFileMaxBytes, 2)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sink.Close() })
	ctx := withCredentialReadLogContext(context.Background(), slog.New(diag.New(sink)), t.Name())
	ctx = withOAuthRetention(ctx, keptSession{data}, t.Name(), "acct", false)
	store := newFileSignInStore(filepath.Join(t.TempDir(), ".credentials.json"))
	for range 3 {
		if _, cause, _ := retainedClaudeSession(ctx, store, now, time.Minute, nil); cause != "" {
			t.Fatalf("the kept session must answer: cause=%q", cause)
		}
	}
	if err := sink.Close(); err != nil {
		t.Fatal(err)
	}
	file, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	got := string(file)
	if strings.Count(got, "using the session Gormlin kept") != 1 || !strings.Contains(got, `"level":"INFO","msg":"Claude Code's saved sign-in is blank`) || !strings.Contains(got, `"durable":true`) ||
		strings.Count(got, `"level":"WARN"`) != 1 || !strings.Contains(got, "it cannot be renewed (refresh_token_unavailable)") {
		t.Fatalf("want one INFO line and one early warning:\n%s", got)
	}
}
