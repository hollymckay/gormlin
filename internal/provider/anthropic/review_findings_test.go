package anthropic

import (
	"bytes"
	"context"
	"encoding/json"

	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/jeffpierce/gormlin/internal/diag"

	"github.com/jeffpierce/gormlin/internal/seam"
)

// attemptRecords runs one Dispatch against replies and returns the attempt
// unit.end records the adapter's logger wrote.
func attemptRecords(t *testing.T, ctx context.Context, req seam.DispatchRequest, replies ...func(http.ResponseWriter)) ([]map[string]any, string) {
	t.Helper()
	return attemptRecordsSink(t, ctx, req, &thinkingSink{}, replies...)
}

// attemptRecordsSink is attemptRecords with the stream sink given.
func attemptRecordsSink(t *testing.T, ctx context.Context, req seam.DispatchRequest, sink seam.StreamSink, replies ...func(http.ResponseWriter)) ([]map[string]any, string) {
	t.Helper()
	n := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("request-id", fmt.Sprintf("req-synthetic-%d", n+1))
		replies[n](w)
		n++
	}))
	defer server.Close()
	var logs bytes.Buffer
	log := slog.New(slog.NewJSONHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	adapter := NewAdapterAtBase("b", server.Client(), server.URL, preflightCodec(func(seam.DispatchRequest) ([]byte, error) {
		return []byte(`{"model":"claude-review-test","max_tokens":2048,"stream":true,"messages":[]}`), nil
	}), NewSSECodec(nil), log)
	if req.Credential == nil {
		req.Credential = betaCredential{}
	}
	_, _ = adapter.Dispatch(ctx, req, sink)
	var out []map[string]any
	for _, line := range strings.Split(strings.TrimSpace(logs.String()), "\n") {
		var rec map[string]any
		if json.Unmarshal([]byte(line), &rec) == nil && rec["msg"] == diag.UnitEventMessage && rec["unit_kind"] == UnitKindAttempt {
			out = append(out, rec)
		}
	}
	return out, logs.String()
}

func causeOf(rec map[string]any) (map[string]any, string) {
	c, _ := rec["cause"].(map[string]any)
	chain, _ := json.Marshal(c["chain"])
	return c, string(chain)
}
