package providerhost

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestOrderedEmbeddingsSortsByIndexAndRefusesGaps(t *testing.T) {
	var r openAIEmbedReply
	r.Data = append(r.Data, struct {
		Index     int       `json:"index"`
		Embedding []float32 `json:"embedding"`
	}{1, []float32{2}}, struct {
		Index     int       `json:"index"`
		Embedding []float32 `json:"embedding"`
	}{0, []float32{1}})
	out, err := orderedEmbeddings(r, 2)
	if err != nil || out.Embeddings[0][0] != 1 || out.Embeddings[1][0] != 2 {
		t.Fatalf("ordered = %+v, %v", out, err)
	}
	r.Data[0].Index = 0 // index 0 twice, index 1 missing
	if _, err := orderedEmbeddings(r, 2); err == nil {
		t.Fatal("repeated index accepted")
	}
	if _, err := orderedEmbeddings(r, 3); err == nil {
		t.Fatal("short reply accepted")
	}
}

func TestPalaceEmbedderSendClassifiesRefusals(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.Header.Get("X-Case"), "long") {
			http.Error(w, `{"error":{"message":"input exceeds maximum context length"}}`, http.StatusBadRequest)
			return
		}
		http.Error(w, `{"error":"nope"}`, http.StatusUnauthorized)
	}))
	defer server.Close()
	e := NewPalaceEmbedder(nil, nil, nil)
	for kase, want := range map[string]string{"long": "embedding_input_exceeds_context", "auth": "embedding_http_401"} {
		req, _ := http.NewRequest(http.MethodPost, server.URL+"/embeddings", nil)
		req.Header.Set("X-Case", kase)
		_, _, err := e.send(req)
		if got := palaceEmbedCause(err); got != want {
			t.Errorf("%s: cause %q, want %q", kase, got, want)
		}
	}
}

func TestOllamaEmbeddersKeepsOnlyEmbeddingCapableModels(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/tags":
			_, _ = w.Write([]byte(`{"models":[{"name":"qwen3-embedding:8b"},{"name":"gemma4:26b"}]}`))
		case "/api/show":
			body, _ := io.ReadAll(r.Body)
			if strings.Contains(string(body), "embedding") {
				_, _ = w.Write([]byte(`{"capabilities":["embedding"],"model_info":{"qwen3.context_length":32768}}`))
				return
			}
			_, _ = w.Write([]byte(`{"capabilities":["completion","tools"],"model_info":{"gemma4.context_length":131072}}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	got, err := NewPalaceEmbedder(nil, nil, nil).ollamaEmbedders(context.Background(), server.URL+"/")
	if err != nil || len(got) != 1 || got[0].Model != "qwen3-embedding:8b" || got[0].ContextTokens != 32768 || !got[0].Verified || got[0].AccountID != "" {
		t.Fatalf("ollama embedders = %+v, %v", got, err)
	}
}

func TestFireworksEmbeddersPagesAndFiltersTheCatalog(t *testing.T) {
	var auth []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auth = append(auth, r.Header.Get("Authorization"))
		if r.URL.Path != "/v1/accounts/fireworks/models" || r.URL.Query().Get("pageSize") != "200" || r.URL.Query().Get("filter") != `kind="EMBEDDING_MODEL"` {
			http.NotFound(w, r)
			return
		}
		if r.URL.Query().Get("pageToken") == "" {
			_, _ = w.Write([]byte(`{"models":[
				{"name":"accounts/fireworks/models/qwen3-embedding-8b","kind":"EMBEDDING_MODEL","contextLength":40960,"supportsServerless":true},
				{"name":"accounts/fireworks/models/qwen3-reranker-8b","kind":"EMBEDDING_MODEL","contextLength":40960,"supportsServerless":true},
				{"name":"accounts/fireworks/models/llama","kind":"HF_BASE_MODEL","contextLength":131072,"supportsServerless":true}
			],"nextPageToken":"p2"}`))
			return
		}
		_, _ = w.Write([]byte(`{"models":[
			{"name":"accounts/fireworks/models/dedicated-embed","kind":"EMBEDDING_MODEL","contextLength":8192,"supportsServerless":false},
			{"name":"accounts/fireworks/models/nomic-embed-text-v1.5","kind":"EMBEDDING_MODEL","contextLength":8192,"supportsServerless":true}
		]}`))
	}))
	defer server.Close()
	got, err := NewPalaceEmbedder(nil, nil, nil).fireworksEmbedders(context.Background(), server.URL+"/inference/v1", bearerKey{"k"}, "acct", "Fireworks")
	if err != nil || len(got) != 2 {
		t.Fatalf("fireworks embedders = %+v, %v", got, err)
	}
	if got[0].Model != "accounts/fireworks/models/nomic-embed-text-v1.5" || got[1].Model != "accounts/fireworks/models/qwen3-embedding-8b" || got[1].ContextTokens != 40960 || !got[1].Verified {
		t.Fatalf("fireworks embedders = %+v", got)
	}
	if len(auth) != 2 || auth[0] != "Bearer k" {
		t.Fatalf("requests carried auth %v, want the lease credential on both pages", auth)
	}
}
