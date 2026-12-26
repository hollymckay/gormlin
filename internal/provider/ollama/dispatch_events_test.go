package ollama

import (
	"encoding/json"

	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"

	"testing"

	"github.com/jeffpierce/gormlin/internal/seam"
)

// fakeLocalOllama answers a local dispatch: inventory, show, the load probe,
// /api/ps and then the chat request with chat.
func fakeLocalOllama(t *testing.T, chat http.HandlerFunc) (*Adapter, seam.DispatchRequest) {
	t.Helper()
	return fakeLocalOllamaLogged(t, chat, nil)
}

// fakeLocalOllamaLogged is fakeLocalOllama writing through log.
func fakeLocalOllamaLogged(t *testing.T, chat http.HandlerFunc, log *slog.Logger) (*Adapter, seam.DispatchRequest) {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/tags":
			_, _ = io.WriteString(w, `{"models":[{"name":"model:latest","model":"model:latest","size":1000,"details":{"context_length":8192}}]}`)
		case "/api/show":
			_, _ = io.WriteString(w, `{"capabilities":["completion"],"model_info":{"llama.context_length":8192}}`)
		case "/api/ps":
			_, _ = io.WriteString(w, `{"models":[{"name":"model:latest","model":"model:latest","context_length":4096}]}`)
		case "/api/chat":
			var body struct {
				Messages []json.RawMessage `json:"messages"`
			}
			raw, _ := io.ReadAll(r.Body)
			_ = json.Unmarshal(raw, &body)
			if len(body.Messages) == 0 {
				_, _ = io.WriteString(w, `{"model":"model:latest","done":true,"done_reason":"load"}`)
				return
			}
			chat(w, r)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(server.Close)
	binding := seam.BindingCoordinate{ModelBindingID: "binding", AccountID: "account", RouteInstanceID: "route", RouteTypeID: localRoute,
		RouteGeneration: 1, VendorModelID: "model:latest", ExecutionMode: seam.ExecutionModeOrdinary}
	adapter, err := NewAdapter(binding, server.URL, server.Client(), nil, log)
	if err != nil {
		t.Fatal(err)
	}
	req := seam.DispatchRequest{Binding: binding, Credential: localTestCredential{},
		Command: seam.SendCommand{Envelope: seam.Envelope{OperationID: "op-1"}, ModelBindingID: binding.ModelBindingID, ExecutionMode: seam.ExecutionModeOrdinary, Stream: true,
			Input: seam.Content{Blocks: []seam.ContentBlock{{Type: seam.ContentBlockText, Text: "hello"}}}}}
	return adapter, req
}
