package providerhost

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/jeffpierce/gormlin/internal/seam"
)

// An embedder that declares a window below seam.MinPalaceEmbeddingContextTokens
// cannot hold one Palace piece, so neither source lists it; a model at the
// minimum, or one that declares no window, is listed. Local test servers only.
func TestEmbedderListRefusesWindowsBelowThePieceFloor(t *testing.T) {
	floor := seam.MinPalaceEmbeddingContextTokens
	windows := map[string]int{"small": floor - 1, "exact": floor, "large": 32768, "undeclared": 0}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/tags":
			_ = json.NewEncoder(w).Encode(map[string]any{"models": []map[string]string{{"name": "small"}, {"name": "exact"}, {"name": "large"}, {"name": "undeclared"}}})
		case "/api/show":
			var body struct{ Model string }
			_ = json.NewDecoder(r.Body).Decode(&body)
			info := map[string]int{}
			if n := windows[body.Model]; n > 0 {
				info["qwen3.context_length"] = n
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"capabilities": []string{"embedding"}, "model_info": info})
		case "/v1/accounts/fireworks/models":
			var rows []map[string]any
			for _, name := range []string{"small", "exact", "large", "undeclared"} {
				rows = append(rows, map[string]any{"name": name, "kind": "EMBEDDING_MODEL", "contextLength": windows[name], "supportsServerless": true})
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"models": rows})
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(server.Close)
	e := &PalaceEmbedder{client: server.Client()}
	want := "exact,large,undeclared"
	local, err := e.ollamaEmbedders(context.Background(), server.URL)
	if err != nil {
		t.Fatal(err)
	}
	hosted, err := e.fireworksEmbedders(context.Background(), server.URL+"/inference/v1", nil, "acct", "FW")
	if err != nil {
		t.Fatal(err)
	}
	for source, options := range map[string][]seam.PalaceEmbedderOption{"ollama": local, "fireworks": hosted} {
		var names []string
		for _, o := range options {
			names = append(names, o.Model)
		}
		if got := strings.Join(names, ","); got != want {
			t.Fatalf("%s listed %q, want %q", source, got, want)
		}
	}
}
