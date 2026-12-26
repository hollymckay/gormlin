package openaicompat

import (
	"bytes"

	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/jeffpierce/gormlin/internal/provider/compatdialect"
	"github.com/jeffpierce/gormlin/internal/providerconfig"
	"github.com/jeffpierce/gormlin/internal/seam"
)

type testCredential struct{}

func (testCredential) ReferenceID() seam.CredentialReferenceID { return "test" }
func (testCredential) Generation() int64                       { return 1 }
func (testCredential) AuthClass() seam.AuthClass               { return seam.AuthClassAPIKey }
func (testCredential) Apply(req *http.Request) error {
	req.Header.Set("Authorization", "Bearer sk-test-secret")
	return nil
}

type recordingSink struct{ events []seam.StreamEvent }

func (s *recordingSink) Emit(e seam.StreamEvent) error { s.events = append(s.events, e); return nil }

func (s *recordingSink) text(kind seam.StreamEventType) string {
	var b strings.Builder
	for _, e := range s.events {
		if e.EventType == kind && e.Delta != nil {
			for _, block := range e.Delta.Blocks {
				b.WriteString(block.Text)
			}
		}
	}
	return b.String()
}

// host is a fake OpenAI-format server that records what it was sent.
type host struct {
	srv      *httptest.Server
	mu       sync.Mutex
	requests []capturedRequest
}

type capturedRequest struct {
	path   string
	auth   string
	body   map[string]any
	rawLen int
}

func newHost(t *testing.T, handler func(w http.ResponseWriter, r *http.Request)) *host {
	h := &host{}
	h.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var body map[string]any
		_ = json.Unmarshal(raw, &body)
		h.mu.Lock()
		h.requests = append(h.requests, capturedRequest{path: r.URL.Path, auth: r.Header.Get("Authorization"), body: body, rawLen: len(raw)})
		h.mu.Unlock()
		handler(w, r)
	}))
	t.Cleanup(h.srv.Close)
	return h
}

func (h *host) count() int { h.mu.Lock(); defer h.mu.Unlock(); return len(h.requests) }

func sse(w http.ResponseWriter, lines ...string) {
	w.Header().Set("Content-Type", "text/event-stream")
	for _, l := range lines {
		fmt.Fprint(w, l, "\n\n")
	}
}

// logBuffer captures slog text output at DEBUG.
type logBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *logBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}
func (b *logBuffer) String() string { b.mu.Lock(); defer b.mu.Unlock(); return b.buf.String() }

func newLogger() (*slog.Logger, *logBuffer) {
	b := &logBuffer{}
	return slog.New(slog.NewTextHandler(b, &slog.HandlerOptions{Level: slog.LevelDebug})), b
}

func testBinding(model string) seam.BindingCoordinate {
	return seam.BindingCoordinate{ModelBindingID: "binding", AccountID: "acct-1", RouteInstanceID: "route-1",
		RouteTypeID: providerconfig.RouteTypeOpenAICompatHTTP, VendorModelID: model, ExecutionMode: seam.ExecutionModeOrdinary}
}

func testSettings(h *host, kind, name string, d compatdialect.Dialect) providerconfig.CompatSettings {
	return providerconfig.CompatSettings{SchemaVersion: providerconfig.SchemaVersion, BaseURL: h.srv.URL + "/v1",
		DisplayName: name, HostKind: kind, PriceSource: compatdialect.PriceUnpriced, Dialect: d.Normalize()}
}

func newAdapter(t *testing.T, h *host, kind, name, model string, d compatdialect.Dialect, tools bool) (*Adapter, *logBuffer) {
	t.Helper()
	log, buf := newLogger()
	var defs func() []seam.ToolDefinition
	if tools {
		defs = func() []seam.ToolDefinition {
			return []seam.ToolDefinition{{Name: "lookup", Description: "look up", InputSchema: json.RawMessage(`{"type":"object","properties":{}}`)}}
		}
	}
	a, err := NewAdapter(testBinding(model), testSettings(h, kind, name, d), h.srv.Client(), defs, log)
	if err != nil {
		t.Fatal(err)
	}
	return a, buf
}

func mustContain(t *testing.T, haystack string, needles ...string) {
	t.Helper()
	for _, n := range needles {
		if !strings.Contains(haystack, n) {
			t.Errorf("missing %q in:\n%s", n, haystack)
		}
	}
}
