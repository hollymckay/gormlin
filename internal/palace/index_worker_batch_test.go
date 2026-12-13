package palace

// The batched index pass: a run that knows its size embeds each record in its
// own request, commits a batch of vectors in one frame, and a record the
// provider refuses fails alone while the rest of its batch lands.

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jeffpierce/gormlin/internal/seam"
)

func TestIndexRunEmbedsInBatchesAndIsolatesARefusedRecord(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	logs := new(unitLogBuffer)
	store, err := Open(ctx, dir, "main", slog.New(slog.NewJSONHandler(logs, nil)))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	const records = 70
	ids := map[string]int64{}
	for i := 0; i < records; i++ {
		command := fmt.Sprintf("batch-%02d", i)
		if i == 41 {
			command = "batch-poison"
		}
		receipt, err := store.MutateMemory(writerCtx(primeAgent), saveMutation(command))
		if err != nil {
			t.Fatal(err)
		}
		ids[command] = receipt.Memory.ID
	}
	var mu sync.Mutex
	largest, requests := 0, 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/embed" {
			http.NotFound(w, r)
			return
		}
		var req struct {
			Input json.RawMessage `json:"input"`
		}
		body, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(body, &req)
		var inputs []string
		if json.Unmarshal(req.Input, &inputs) != nil {
			var one string
			_ = json.Unmarshal(req.Input, &one)
			inputs = []string{one}
		}
		mu.Lock()
		requests++
		largest = max(largest, len(inputs))
		mu.Unlock()
		if strings.Contains(string(body), "body batch-poison") {
			http.Error(w, `{"error":"the input length exceeds the context length"}`, http.StatusBadRequest)
			return
		}
		vectors := make([]string, len(inputs))
		for i := range vectors {
			vectors[i] = "[0.2,0.4,0.6]"
		}
		fmt.Fprintf(w, `{"model":"test-embed:latest","embeddings":[%s]}`, strings.Join(vectors, ","))
	}))
	defer server.Close()
	store.ConfigureEmbedding(EmbeddingConfig{Revision: 1, OllamaURL: server.URL, Model: "test-embed:latest", TimeoutSeconds: 10})
	owner := NewIndexService(ctx, store)
	t.Cleanup(func() { _ = owner.Close() })
	// The saves' automatic embeddings run on their own and can reach the
	// embedder after the run starts (an extra request about 1 run in 3); let
	// them settle, then count only the run's requests.
	waitNoQueuedAutoEmbeds(t, store)
	mu.Lock()
	largest, requests = 0, 0
	mu.Unlock()

	started, err := owner.StartIndex(writerCtx(primeAgent), seam.PalaceIndexStart{CommandID: "idx-batch", Database: "main", Mode: "all"})
	if err != nil || started.Total != records {
		t.Fatalf("start = %+v, %v", started, err)
	}
	settled := waitIndexRunSettled(t, owner, started.RunID)
	if settled.Succeeded != records-1 || settled.Failed != 1 || settled.State != seam.PalaceIndexState(indexStateCompletedErrors) {
		t.Fatalf("run settled as %+v; want %d succeeded and the one refused record failed", settled, records-1)
	}
	mu.Lock()
	defer mu.Unlock()
	if largest != 1 {
		t.Fatalf("largest embed request carried %d inputs, want 1 (one record per request)", largest)
	}
	if requests != records {
		t.Fatalf("embed requests = %d, want one per record (%d)", requests, records)
	}
	// 70 records: the first commits alone (it learns the profile), then the
	// rest in batches of indexBatchRecords; the refused record is not stored.
	var batchSizes []float64
	for _, rec := range logs.records(t) {
		if rec["action"] == "embed_batch" {
			batchSizes = append(batchSizes, rec["records"].(float64))
		}
	}
	if fmt.Sprint(batchSizes) != "[32 31 5]" {
		t.Fatalf("batch commits stored %v records, want [32 31 5]", batchSizes)
	}
	for command, id := range ids {
		memory, err := store.Get(ctx, "main", id)
		if err != nil {
			t.Fatal(err)
		}
		if embedded := len(memory.Vector) == 3; embedded == (command == "batch-poison") {
			t.Fatalf("memory %d (%s) vector=%d", id, command, len(memory.Vector))
		}
	}
	// The batch frames replay: a reopened store holds every committed vector.
	_ = owner.Close()
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := Open(ctx, dir, "main", slog.New(slog.NewJSONHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	for command, id := range ids {
		memory, err := reopened.Get(ctx, "main", id)
		if err != nil {
			t.Fatal(err)
		}
		if embedded := len(memory.Vector) == 3; embedded == (command == "batch-poison") {
			t.Fatalf("after reopen memory %d (%s) vector=%d", id, command, len(memory.Vector))
		}
	}
}

// waitNoQueuedAutoEmbeds waits until no automatic embedding of "main" is
// queued, so a test's embedder counts see only what it starts next.
func waitNoQueuedAutoEmbeds(t *testing.T, store *Store) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		store.mu.Lock()
		engine, err := store.readExistingEngineLocked("main")
		queued := 0
		if err == nil {
			for _, job := range engine.AutoEmbeds {
				if job.State == "queued" {
					queued++
				}
			}
		}
		store.mu.Unlock()
		if err == nil && queued == 0 {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("%d automatic embeddings still queued (%v)", queued, err)
		}
		time.Sleep(10 * time.Millisecond)
	}
}
