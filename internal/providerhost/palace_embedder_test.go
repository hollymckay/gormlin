package providerhost

import (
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
