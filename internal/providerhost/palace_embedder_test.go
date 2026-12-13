package providerhost

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/jeffpierce/gormlin/internal/seam"
	"github.com/jeffpierce/gormlin/internal/usagevaluation"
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

// One hosted embedding, end to end through the real usage ledger and a
// pricing store bound to a published-style rate: the request is recorded
// complete with the host's prompt tokens, and is priced at input × rate.
// This is the path a unit test with a fake writer cannot see: the ledger
// refuses an observation it does not accept.
func TestPalaceEmbedderRecordsAndPricesThroughTheLedger(t *testing.T) {
	ctx := context.Background()
	host := launchCompatPriceHostServing(t, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"object":"list","model":"test/embed","data":[{"index":0,"embedding":[0.5,0.25]}],"usage":{"prompt_tokens":2000000,"total_tokens":2000000}}`)
	})
	// A host that states a price is metered even on this computer.
	host.saveSettingsDirectly(t, map[string]any{"price_source": "operator", "model_prices": map[string]any{"test/embed": map[string]string{"input_per_million": "0.10", "output_per_million": "0"}}})
	embedder := NewPalaceEmbedder(host.authority, host.resources, slog.New(slog.NewTextHandler(host.logs, nil)))
	reply, err := embedder.EmbedRemote(ctx, seam.PalaceRemoteEmbedRequest{AccountID: host.account, Model: "test/embed", Inputs: []string{"hello"}})
	if err != nil {
		t.Fatalf("embed: %v", err)
	}
	if len(reply.Embeddings) != 1 || reply.PromptTokens != 2000000 {
		t.Fatalf("reply = %d vectors, %d tokens", len(reply.Embeddings), reply.PromptTokens)
	}
	lines := host.logs.lines("palace embedding request")
	if len(lines) != 1 || !strings.Contains(lines[0], "outcome=observed") {
		t.Fatalf("request log = %q", lines)
	}
	attempt := regexp.MustCompile(`attempt_id=(\w+)`).FindStringSubmatch(lines[0])
	views, err := host.resources.Usage.AttemptsByID(ctx, []seam.OpaqueID{seam.OpaqueID(attempt[1])})
	if err != nil || len(views) != 1 {
		t.Fatalf("attempt %s: %v %d", attempt[1], err, len(views))
	}
	v := views[0]
	if v.Outcome != "completed" || v.Counters.InputTokens == nil || *v.Counters.InputTokens != 2000000 || v.Attribution.Purpose != "palace_embedding" {
		t.Fatalf("ledger row: outcome %q purpose %q counters %+v", v.Outcome, v.Attribution.Purpose, v.Counters)
	}
	estimate, cause := usagevaluation.New(host.resources.Usage, host.prices, "standard").Quote(ctx, v)
	if cause != "" || estimate.Coverage != "complete" || estimate.Amount == nil || *estimate.Amount != "0.2" {
		t.Fatalf("priced: cause %q coverage %q amount %v missing %v", cause, estimate.Coverage, estimate.Amount, estimate.MissingCategories)
	}
}

// QuoteRemote prices input tokens on the embedding account by the same
// quoter money admission uses, and reports the ledger's measured rate from
// the request already sent. It sends nothing.
func TestPalaceEmbedderQuotesTokensAndRateWithoutSending(t *testing.T) {
	ctx := context.Background()
	sent := 0
	host := launchCompatPriceHostServing(t, func(w http.ResponseWriter, _ *http.Request) {
		sent++
		// The ledger's rate is elapsed time over tokens; a reply faster than the
		// clock's resolution has no elapsed time to measure.
		time.Sleep(20 * time.Millisecond)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"object":"list","model":"test/embed","data":[{"index":0,"embedding":[0.5,0.25]}],"usage":{"prompt_tokens":2000000,"total_tokens":2000000}}`)
	})
	host.saveSettingsDirectly(t, map[string]any{"price_source": "operator", "model_prices": map[string]any{"test/embed": map[string]string{"input_per_million": "0.10", "output_per_million": "0"}}})
	host.resources.Usage.SetMoneyPriceQuoter(usagevaluation.New(host.resources.Usage, host.prices, "standard").Quote)
	embedder := NewPalaceEmbedder(host.authority, host.resources, slog.New(slog.NewTextHandler(host.logs, nil)))
	if _, err := embedder.EmbedRemote(ctx, seam.PalaceRemoteEmbedRequest{AccountID: host.account, Model: "test/embed", Inputs: []string{"hello"}}); err != nil {
		t.Fatalf("embed: %v", err)
	}
	quote, err := embedder.QuoteRemote(ctx, seam.PalaceRemoteQuoteRequest{AccountID: host.account, Model: "test/embed", InputTokens: 3000000})
	if err != nil {
		t.Fatalf("quote: %v", err)
	}
	if quote.Cause != "" || quote.Amount == nil || *quote.Amount != "0.3" {
		t.Fatalf("quote amount %v cause %q; want 0.3 (3M tokens at $0.10/M)", quote.Amount, quote.Cause)
	}
	if quote.RateSamples != 1 || quote.SecondsPerToken <= 0 {
		t.Fatalf("rate %v over %d samples; want the one 2M-token request", quote.SecondsPerToken, quote.RateSamples)
	}
	if sent != 1 {
		t.Fatalf("the quote sent a request: %d sent", sent)
	}
}
