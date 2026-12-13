package palace

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/jeffpierce/gormlin/internal/seam"
)

type fakeRemoteEmbedder struct {
	mu       sync.Mutex
	requests []seam.PalaceRemoteEmbedRequest
	// auto counts requests from automatic embedding of a save (command
	// palace-auto-...), which runs on its own and may race a test's index
	// run; they are kept out of requests.
	auto   int
	quotes []seam.PalaceRemoteQuoteRequest
	quote  seam.PalaceRemoteQuote
	fail   func(seam.PalaceRemoteEmbedRequest) error
	model  string
}

func (f *fakeRemoteEmbedder) QuoteRemote(_ context.Context, r seam.PalaceRemoteQuoteRequest) (seam.PalaceRemoteQuote, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.quotes = append(f.quotes, r)
	return f.quote, nil
}

func (f *fakeRemoteEmbedder) EmbedRemote(ctx context.Context, r seam.PalaceRemoteEmbedRequest) (seam.PalaceRemoteEmbedReply, error) {
	trace, _ := ctx.Value(embeddingTraceKey{}).(embeddingTrace)
	f.mu.Lock()
	if strings.HasPrefix(trace.CommandID, "palace-auto-") {
		f.auto++
	} else {
		f.requests = append(f.requests, r)
	}
	f.mu.Unlock()
	if f.fail != nil {
		if err := f.fail(r); err != nil {
			return seam.PalaceRemoteEmbedReply{}, err
		}
	}
	model := r.Model
	if f.model != "" {
		model = f.model
	}
	out := seam.PalaceRemoteEmbedReply{Model: model, PromptTokens: int64(len(r.Inputs))}
	for i := range r.Inputs {
		out.Embeddings = append(out.Embeddings, []float32{1, float32(i + 1)})
	}
	return out, nil
}

func openRemoteStore(t *testing.T, remote seam.PalaceRemoteEmbedder, contextTokens int) *Store {
	t.Helper()
	store, err := Open(context.Background(), t.TempDir(), "fixture", slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	// OllamaURL points nowhere: a hosted embedder must never fall back to it.
	store.ConfigureEmbedding(EmbeddingConfig{Revision: 1, OllamaURL: "http://127.0.0.1:1", Model: "accounts/fireworks/models/qwen3-embedding-8b",
		TimeoutSeconds: 10, AccountID: "acct-fw", ContextTokens: contextTokens})
	if remote != nil {
		store.SetRemoteEmbedder(remote)
	}
	return store
}

func TestRemoteEmbeddingSendsOneRequestThroughTheAccount(t *testing.T) {
	remote := &fakeRemoteEmbedder{}
	store := openRemoteStore(t, remote, 0)
	vectors, profile, err := store.generateEmbeddings(context.Background(), []string{"a", "b", "c"})
	if err != nil {
		t.Fatal(err)
	}
	if len(remote.requests) != 1 || remote.requests[0].AccountID != "acct-fw" || len(remote.requests[0].Inputs) != 3 {
		t.Fatalf("requests = %+v, want one request with 3 inputs to acct-fw", remote.requests)
	}
	if len(vectors) != 3 || vectors[2][1] != 3 || profile.Dimensions != 2 || profile.Model != "accounts/fireworks/models/qwen3-embedding-8b" {
		t.Fatalf("vectors %v profile %+v", vectors, profile)
	}
}

func TestRemoteEmbeddingRefusesAnotherModelAndMissingSender(t *testing.T) {
	store := openRemoteStore(t, &fakeRemoteEmbedder{model: "other"}, 0)
	if _, _, err := store.generateEmbeddings(context.Background(), []string{"a"}); err == nil || !strings.Contains(errCause(err), "invalid_embedding_result") {
		t.Fatalf("other model accepted: %v", err)
	}
	unwired := openRemoteStore(t, nil, 0)
	if _, _, err := unwired.generateEmbeddings(context.Background(), []string{"a"}); errCause(err) != "embedding_remote_unavailable" {
		t.Fatalf("missing sender: %v, want embedding_remote_unavailable (never Ollama)", err)
	}
}

// The context window is checked before sending: an input estimated over it
// is refused with the over-context cause and nothing is sent.
func TestRemoteEmbeddingContextWindowRefusesBeforeSending(t *testing.T) {
	remote := &fakeRemoteEmbedder{}
	store := openRemoteStore(t, remote, 512)
	long := strings.Repeat("x", 512*3)
	if _, _, err := store.generateEmbeddings(context.Background(), []string{long}); errCause(err) != embeddingInputTooLongCause {
		t.Fatalf("over-window input: %v", err)
	}
	if len(remote.requests) != 0 {
		t.Fatalf("an over-window input was sent")
	}
}

// Local Ollama gets options.num_ctx only when a window is set.
func TestOllamaNumCtxFollowsContextTokens(t *testing.T) {
	var bodies []map[string]any
	var mu sync.Mutex
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		mu.Lock()
		bodies = append(bodies, body)
		mu.Unlock()
		_, _ = w.Write([]byte(`{"model":"fixture","embeddings":[[1,0]]}`))
	}))
	defer server.Close()
	store, err := Open(context.Background(), t.TempDir(), "fixture", slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	for i, n := range []int{0, 4096} {
		store.ConfigureEmbedding(EmbeddingConfig{Revision: uint64(i + 1), OllamaURL: server.URL, Model: "fixture", KeepAlive: "0", TimeoutSeconds: 10, ContextTokens: n})
		if _, _, err := store.generateEmbeddings(context.Background(), []string{"x"}); err != nil {
			t.Fatal(err)
		}
	}
	if _, has := bodies[0]["options"]; has {
		t.Fatalf("options sent with no window: %v", bodies[0])
	}
	if opts, _ := bodies[1]["options"].(map[string]any); opts["num_ctx"] != float64(4096) {
		t.Fatalf("options = %v, want num_ctx 4096", bodies[1]["options"])
	}
}

func errCause(err error) string {
	var typed seam.TypedError
	if errors.As(err, &typed) {
		return typed.UnderlyingCause.Type
	}
	return ""
}

// With a hosted embedder an index batch is one request; a batch holding a
// refused record falls back to one request per record, so only that record
// fails and the rest still commit.
func TestRemoteIndexRunSendsOneRequestPerBatch(t *testing.T) {
	ctx := context.Background()
	logs := new(unitLogBuffer)
	store, err := Open(ctx, t.TempDir(), "main", slog.New(slog.NewJSONHandler(logs, nil)))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	const records = 70
	for i := 0; i < records; i++ {
		command := fmt.Sprintf("remote-%02d", i)
		if i == 41 {
			command = "remote-poison"
		}
		if _, err := store.MutateMemory(writerCtx(primeAgent), saveMutation(command)); err != nil {
			t.Fatal(err)
		}
	}
	remote := &fakeRemoteEmbedder{fail: func(r seam.PalaceRemoteEmbedRequest) error {
		for _, in := range r.Inputs {
			if strings.Contains(in, "body remote-poison") {
				return seam.TypedError{UnderlyingCause: seam.UnderlyingCause{Type: embeddingInputTooLongCause, Message: embeddingInputTooLongCause}}
			}
		}
		return nil
	}}
	store.ConfigureEmbedding(EmbeddingConfig{Revision: 1, OllamaURL: "http://127.0.0.1:1", Model: "remote-embed", TimeoutSeconds: 10, AccountID: "acct"})
	store.SetRemoteEmbedder(remote)
	owner := NewIndexService(ctx, store)
	t.Cleanup(func() { _ = owner.Close() })
	started, err := owner.StartIndex(writerCtx(primeAgent), seam.PalaceIndexStart{CommandID: "idx-remote", Database: "main", Mode: "all"})
	if err != nil || started.Total != records {
		t.Fatalf("start = %+v, %v", started, err)
	}
	settled := waitIndexRunSettled(t, owner, started.RunID)
	if settled.Succeeded != records-1 || settled.Failed != 1 {
		t.Fatalf("run settled as %+v; want %d succeeded and 1 failed", settled, records-1)
	}
	remote.mu.Lock()
	defer remote.mu.Unlock()
	var sizes []int
	for _, r := range remote.requests {
		sizes = append(sizes, len(r.Inputs))
	}
	// First record alone (learns the profile), a 32-record batch, the
	// 32-record batch holding the poison (refused whole, then 32 singles), and
	// the last 5 as one request.
	want := "[1 32 32 " + strings.TrimSpace(strings.Repeat("1 ", 32)) + " 5]"
	if fmt.Sprint(sizes) != want {
		t.Fatalf("request sizes %v\nwant %s", sizes, want)
	}
}
