package credentialsource

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jeffpierce/gormlin/internal/credentialauthority"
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
