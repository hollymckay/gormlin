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
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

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
	window := seam.MinPalaceEmbeddingContextTokens
	store := openRemoteStore(t, remote, window)
	long := strings.Repeat("x", window*3)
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
	for i, n := range []int{0, 8192} {
		store.ConfigureEmbedding(EmbeddingConfig{Revision: uint64(i + 1), OllamaURL: server.URL, Model: "fixture", KeepAlive: "0", TimeoutSeconds: 10, ContextTokens: n})
		if _, _, err := store.generateEmbeddings(context.Background(), []string{"x"}); err != nil {
			t.Fatal(err)
		}
	}
	if _, has := bodies[0]["options"]; has {
		t.Fatalf("options sent with no window: %v", bodies[0])
	}
	if opts, _ := bodies[1]["options"].(map[string]any); opts["num_ctx"] != float64(8192) {
		t.Fatalf("options = %v, want num_ctx 8192", bodies[1]["options"])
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
	// First record alone (learns the profile), then one wave in flight at
	// once: a 32-record batch, the 32-record batch holding the poison (refused
	// whole, then 32 singles), and the last 5. Requests in a wave race, so
	// their sizes are compared in sorted order.
	sort.Ints(sizes)
	want := "[" + strings.Repeat("1 ", 33) + "5 32 32]"
	if fmt.Sprint(sizes) != want {
		t.Fatalf("request sizes %v\nwant %s", sizes, want)
	}
}

// A repair run batches like any other once its first embedding has learned the
// model's size (it went one request per record before: 18,472 records took
// 18,472 requests). A target that something else embedded with the configured
// model while the run waited is dropped, not embedded again.
func TestRemoteRepairRunBatchesAndSkipsRowsEmbeddedMeanwhile(t *testing.T) {
	ctx := context.Background()
	store, err := Open(ctx, t.TempDir(), "main", slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	const records = 40
	var ids []int64
	for i := 0; i < records; i++ {
		receipt, err := store.MutateMemory(writerCtx(primeAgent), saveMutation(fmt.Sprintf("repair-%02d", i)))
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, receipt.Memory.ID)
	}
	// Every record starts with another model's vector: all repair targets.
	store.ConfigureEmbedding(EmbeddingConfig{Revision: 1, OllamaURL: "http://127.0.0.1:1", Model: "old-embed", TimeoutSeconds: 10, AccountID: "acct"})
	store.SetRemoteEmbedder(&fakeRemoteEmbedder{})
	owner := NewIndexService(ctx, store)
	t.Cleanup(func() { _ = owner.Close() })
	waitNoQueuedAutoEmbeds(t, store)
	first, err := owner.StartIndex(writerCtx(primeAgent), seam.PalaceIndexStart{CommandID: "idx-old", Database: "main", Mode: "all"})
	if err != nil {
		t.Fatal(err)
	}
	if got := waitIndexRunSettled(t, owner, first.RunID); got.Succeeded != records {
		t.Fatalf("old-model run settled as %+v", got)
	}

	last := ids[records-1]
	var once atomic.Bool // not sync.Once: the embed below re-enters this hook
	remote := &fakeRemoteEmbedder{}
	remote.fail = func(seam.PalaceRemoteEmbedRequest) error {
		// During the run's first (learning) request, the last record is
		// embedded with the configured model by someone else.
		if once.CompareAndSwap(false, true) {
			if _, err := store.EmbedMemory(writerCtx(primeAgent), seam.PalaceEmbedRequest{CommandID: "meanwhile", Database: "main", MemoryID: last}); err != nil {
				t.Errorf("embed meanwhile: %v", err)
			}
		}
		return nil
	}
	store.ConfigureEmbedding(EmbeddingConfig{Revision: 2, OllamaURL: "http://127.0.0.1:1", Model: "remote-embed", TimeoutSeconds: 10, AccountID: "acct"})
	store.SetRemoteEmbedder(remote)
	waitNoQueuedAutoEmbeds(t, store)
	// The first run's worker frees its slot just after its end is saved.
	var started seam.PalaceIndexRun
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		started, err = owner.StartIndex(writerCtx(primeAgent), seam.PalaceIndexStart{CommandID: "idx-repair", Database: "main", Mode: "repair"})
		if err == nil || !strings.Contains(err.Error(), "Another index run is active") || time.Now().After(deadline) {
			break
		}
	}
	if err != nil || started.Total != records {
		t.Fatalf("start = %+v, %v", started, err)
	}
	settled := waitIndexRunSettled(t, owner, started.RunID)
	if settled.State != seam.PalaceIndexState(indexStateCompleted) || settled.Total != records-1 || settled.Succeeded != records-1 || settled.Failed != 0 {
		t.Fatalf("repair run settled as %+v; want %d succeeded and the record embedded meanwhile dropped", settled, records-1)
	}
	remote.mu.Lock()
	var sizes []int
	for _, r := range remote.requests {
		sizes = append(sizes, len(r.Inputs))
	}
	remote.mu.Unlock()
	// The learning record alone, the record embedded meanwhile, then the 38
	// left as 32 + 6 in one wave: the dropped record is never sent again.
	sort.Ints(sizes)
	if fmt.Sprint(sizes) != "[1 1 6 32]" {
		t.Fatalf("request sizes %v, want [1 1 6 32] in any order", sizes)
	}
	for _, id := range ids {
		memory, err := store.Get(ctx, "main", id)
		if err != nil {
			t.Fatal(err)
		}
		if memory.EmbedModel != "remote-embed" {
			t.Fatalf("memory %d embedded by %q", id, memory.EmbedModel)
		}
	}
}

// A hosted index run keeps indexRemoteRequests batches in flight at once: the
// fake holds every request until that many are waiting together, so the run
// can finish only if they really are concurrent. The vectors still commit in
// record order: each memory's vector is the one its own input got.
func TestRemoteIndexRunSendsBatchesConcurrently(t *testing.T) {
	ctx := context.Background()
	store, err := Open(ctx, t.TempDir(), "main", slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	// 1 learning record, then exactly one full wave of full batches.
	records := 1 + indexRemoteRequests*indexBatchInputs
	var ids []int64
	for i := 0; i < records; i++ {
		receipt, err := store.MutateMemory(writerCtx(primeAgent), saveMutation(fmt.Sprintf("wave-%04d", i)))
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, receipt.Memory.ID)
	}
	var mu sync.Mutex
	waiting, peak := 0, 0
	release := make(chan struct{})
	remote := &fakeRemoteEmbedder{}
	remote.fail = func(r seam.PalaceRemoteEmbedRequest) error {
		if len(r.Inputs) == 1 {
			return nil // the learning request goes alone
		}
		mu.Lock()
		waiting++
		peak = max(peak, waiting)
		if waiting == indexRemoteRequests {
			close(release)
		}
		mu.Unlock()
		select {
		case <-release:
			return nil
		case <-time.After(5 * time.Second):
			return errors.New("requests were not concurrent")
		}
	}
	// The vector's second component encodes which memory it was for: the
	// fake's per-input vector is [1, i+1]; replace it with the memory's number.
	store.ConfigureEmbedding(EmbeddingConfig{Revision: 1, OllamaURL: "http://127.0.0.1:1", Model: "remote-embed", TimeoutSeconds: 10, AccountID: "acct"})
	store.SetRemoteEmbedder(numberingRemote{remote})
	// Automatic embeddings of the saves may run alongside: they are single
	// requests (let through above) and get the same numbered vectors.
	owner := NewIndexService(ctx, store)
	t.Cleanup(func() { _ = owner.Close() })
	started, err := owner.StartIndex(writerCtx(primeAgent), seam.PalaceIndexStart{CommandID: "idx-wave", Database: "main", Mode: "all"})
	if err != nil || started.Total != records {
		t.Fatalf("start = %+v, %v", started, err)
	}
	settled := waitIndexRunSettled(t, owner, started.RunID)
	if settled.Succeeded != records || settled.Failed != 0 {
		t.Fatalf("run settled as %+v; want all %d succeeded (peak in flight %d)", settled, records, peak)
	}
	if peak != indexRemoteRequests {
		t.Fatalf("peak requests in flight %d, want %d", peak, indexRemoteRequests)
	}
	for i, id := range ids {
		memory, err := store.Get(ctx, "main", id)
		if err != nil {
			t.Fatal(err)
		}
		if len(memory.Vector) != 2 || memory.Vector[1] != float32(i) {
			t.Fatalf("memory %d (wave-%04d) has vector %v, want [1 %d]", id, i, memory.Vector, i)
		}
	}
}

// numberingRemote answers each input with [1, n], n read from the input's
// "wave-NNNN" command text, so a vector committed to the wrong memory shows.
type numberingRemote struct{ *fakeRemoteEmbedder }

func (n numberingRemote) EmbedRemote(ctx context.Context, r seam.PalaceRemoteEmbedRequest) (seam.PalaceRemoteEmbedReply, error) {
	out, err := n.fakeRemoteEmbedder.EmbedRemote(ctx, r)
	if err != nil {
		return out, err
	}
	for i, in := range r.Inputs {
		at := strings.Index(in, "wave-")
		var k int
		if at >= 0 {
			fmt.Sscanf(in[at+len("wave-"):], "%04d", &k)
		}
		out.Embeddings[i] = []float32{1, float32(k)}
	}
	return out, nil
}

// A rate limit is retried, whole, after a wait; it never falls back to one
// request per record (that would send the same refused traffic 32 times).
func TestRemoteIndexRunRetriesARateLimitWithoutSplitting(t *testing.T) {
	saved := indexRemoteRetryDelays
	indexRemoteRetryDelays = []time.Duration{time.Millisecond, time.Millisecond, time.Millisecond}
	t.Cleanup(func() { indexRemoteRetryDelays = saved })
	ctx := context.Background()
	store, err := Open(ctx, t.TempDir(), "main", slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	const records = 33
	for i := 0; i < records; i++ {
		if _, err := store.MutateMemory(writerCtx(primeAgent), saveMutation(fmt.Sprintf("limit-%02d", i))); err != nil {
			t.Fatal(err)
		}
	}
	limited := seam.TypedError{UnderlyingCause: seam.UnderlyingCause{Type: "embedding_http_429", Message: "embedding_http_429"}}
	var refusals atomic.Int32
	remote := &fakeRemoteEmbedder{}
	remote.fail = func(r seam.PalaceRemoteEmbedRequest) error {
		if len(r.Inputs) > 1 && refusals.Add(1) <= 2 {
			return limited
		}
		return nil
	}
	store.ConfigureEmbedding(EmbeddingConfig{Revision: 1, OllamaURL: "http://127.0.0.1:1", Model: "remote-embed", TimeoutSeconds: 10, AccountID: "acct"})
	store.SetRemoteEmbedder(remote)
	owner := NewIndexService(ctx, store)
	t.Cleanup(func() { _ = owner.Close() })
	waitNoQueuedAutoEmbeds(t, store)
	started, err := owner.StartIndex(writerCtx(primeAgent), seam.PalaceIndexStart{CommandID: "idx-limit", Database: "main", Mode: "all"})
	if err != nil {
		t.Fatal(err)
	}
	if settled := waitIndexRunSettled(t, owner, started.RunID); settled.Succeeded != records {
		t.Fatalf("run settled as %+v", settled)
	}
	remote.mu.Lock()
	var sizes []int
	for _, r := range remote.requests {
		sizes = append(sizes, len(r.Inputs))
	}
	remote.mu.Unlock()
	// The learning record, then the 32-record batch three times: refused,
	// refused, accepted. No single-record requests.
	if fmt.Sprint(sizes) != "[1 32 32 32]" {
		t.Fatalf("request sizes %v, want [1 32 32 32]", sizes)
	}
	// A limit that outlasts every retry fails the batch's records with the
	// limit, still without splitting.
	if !remoteOutage(limited) || remoteOutage(seam.TypedError{UnderlyingCause: seam.UnderlyingCause{Type: embeddingInputTooLongCause}}) {
		t.Fatal("remoteOutage misclassifies")
	}
}

// The next wave's requests are sent before the previous wave commits: the
// first index commit is held at the Store lock (embeddingCommitLockWaited)
// until a batch of the second wave reaches the provider. Before the pipeline
// the second wave was read only after the first committed, so the hold timed
// out.
func TestRemoteIndexRunSendsTheNextWaveWhileCommitting(t *testing.T) {
	ctx := context.Background()
	store, err := Open(ctx, t.TempDir(), "main", slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	// 1 learning record, then two full waves of full batches.
	records := 1 + 2*indexRemoteRequests*indexBatchInputs
	var ids []int64
	for i := 0; i < records; i++ {
		receipt, err := store.MutateMemory(writerCtx(primeAgent), saveMutation(fmt.Sprintf("wave-%04d", i)))
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, receipt.Memory.ID)
	}
	var batches atomic.Int64
	secondWave := make(chan struct{})
	var once atomic.Bool
	remote := &fakeRemoteEmbedder{}
	remote.fail = func(r seam.PalaceRemoteEmbedRequest) error {
		if len(r.Inputs) > 1 && batches.Add(1) == indexRemoteRequests+1 {
			close(secondWave)
		}
		return nil
	}
	var overlapped atomic.Bool
	var held atomic.Bool
	previous := embeddingCommitLockWaited
	embeddingCommitLockWaited = func(context.Context) {
		if batches.Load() < indexRemoteRequests || !once.CompareAndSwap(false, true) {
			return
		}
		held.Store(true)
		select {
		case <-secondWave:
			overlapped.Store(true)
		case <-time.After(5 * time.Second):
		}
	}
	t.Cleanup(func() { embeddingCommitLockWaited = previous })
	store.ConfigureEmbedding(EmbeddingConfig{Revision: 1, OllamaURL: "http://127.0.0.1:1", Model: "remote-embed", TimeoutSeconds: 10, AccountID: "acct"})
	store.SetRemoteEmbedder(numberingRemote{remote})
	owner := NewIndexService(ctx, store)
	t.Cleanup(func() { _ = owner.Close() })
	started, err := owner.StartIndex(writerCtx(primeAgent), seam.PalaceIndexStart{CommandID: "idx-overlap", Database: "main", Mode: "all"})
	if err != nil || started.Total != records {
		t.Fatalf("start = %+v, %v", started, err)
	}
	settled := waitIndexRunSettled(t, owner, started.RunID)
	if settled.Succeeded != records || settled.Failed != 0 {
		t.Fatalf("run settled as %+v; want all %d succeeded", settled, records)
	}
	if !held.Load() || !overlapped.Load() {
		t.Fatalf("held %v, overlapped %v: the second wave was not in flight during the first commit", held.Load(), overlapped.Load())
	}
	for i, id := range ids {
		memory, err := store.Get(ctx, "main", id)
		if err != nil {
			t.Fatal(err)
		}
		if len(memory.Vector) != 2 || memory.Vector[1] != float32(i) {
			t.Fatalf("memory %d (wave-%04d) has vector %v, want [1 %d]", id, i, memory.Vector, i)
		}
	}
}
