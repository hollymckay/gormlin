package palace

// engine_published_test.go — regression support for the published-engine
// invariant (gormlin_bugs:580): views and writers now share one decoded engine
// per database, so a mutation that wrote through it would silently change what
// every held view answers. These tests hold a published engine, run every
// mutation kind the Store has, and compare.

import (
	"bytes"
	"context"
	"encoding/gob"
	"fmt"

	"net/http"
	"net/http/httptest"

	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jeffpierce/gormlin/internal/seam"
)

// engineImage is a gob round trip of an engine: an independent copy that a
// later write through the original cannot reach.
func engineImage(t *testing.T, engine *snapshotData) *snapshotData {
	t.Helper()
	var buf bytes.Buffer
	if err := gob.NewEncoder(&buf).Encode(engine); err != nil {
		t.Fatal(err)
	}
	var out snapshotData
	if err := gob.NewDecoder(&buf).Decode(&out); err != nil {
		t.Fatal(err)
	}
	return &out
}

func engineTestServer(t *testing.T) *httptest.Server {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/tags":
			fmt.Fprintf(w, `{"models":[{"name":"test-embed:latest","digest":"sha256:%s"}]}`, strings.Repeat("a", 64))
		case "/api/embed":
			fmt.Fprint(w, `{"model":"test-embed:latest","embeddings":[[0.3,0.5,0.7]]}`)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(server.Close)
	return server
}

func engineTestSave(t *testing.T, store *Store, command, subject, content string) int64 {
	t.Helper()
	receipt, err := store.MutateMemory(context.Background(), seam.PalaceMemoryMutation{CommandID: command, Database: "main", Action: "save",
		Memory: seam.PalaceMemory{MemoryType: "note", Subject: subject, Content: content}})
	if err != nil {
		t.Fatalf("save %s: %v", command, err)
	}
	return receipt.Memory.ID
}

func publishedNow(store *Store, database string) (*snapshotData, *publishedEngine) {
	store.mu.Lock()
	defer store.mu.Unlock()
	return store.engines[database], store.published[database]
}

// syncBuffer is a log sink safe for the Store's background writers.
type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// engineTestIndexRun runs one real index run (mode all) and lets the
// automatic-embedding queue drain, both through the Store's own workers.
func engineTestIndexRun(ctx context.Context, store *Store) error {
	owner := NewIndexService(ctx, store)
	defer owner.Close()
	if _, err := owner.StartIndex(ctx, seam.PalaceIndexStart{CommandID: "engine-index", Database: "main", Archive: "all", Mode: "all"}); err != nil {
		return err
	}
	deadline := time.Now().Add(10 * time.Second)
	for {
		owner.mu.Lock()
		idle := len(owner.autoActive) == 0 && len(owner.active) == 0
		owner.mu.Unlock()
		if idle {
			return nil
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("index service did not go idle")
		}
		time.Sleep(10 * time.Millisecond)
	}
}
