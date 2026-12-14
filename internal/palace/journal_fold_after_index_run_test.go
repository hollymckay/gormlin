package palace

// journal_fold_after_index_run_test.go - an index run that ends with its
// journal under the wal_size limit still folds its state frames into the
// snapshot (foldAfterIndexRunLocked). Without it, vgc kept 302 state frames
// (1.26 GB) in its journal: the run ended 16 MB under a quarter of its 5.1 GB
// snapshot, and every close fold was cut short by the 5 s shutdown budget.

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jeffpierce/gormlin/internal/seam"
)

func TestIndexRunEndFoldsStateFramesUnderTheSizeLimit(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	store, err := Open(ctx, dir, "main", slog.Default())
	if err != nil {
		t.Fatal(err)
	}
	waitOpenSweep(t, store)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/tags":
			fmt.Fprintf(w, `{"models":[{"name":"test-embed:latest","digest":"sha256:%s"}]}`, strings.Repeat("a", 64))
		case "/api/embed":
			fmt.Fprint(w, `{"model":"test-embed:latest","embeddings":[[0.2,0.4,0.6]]}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	store.ConfigureEmbedding(EmbeddingConfig{Revision: 1, OllamaURL: server.URL, Model: "test-embed:latest", TimeoutSeconds: 10})
	var ids []int64
	for i := 0; i < 3; i++ {
		saved, err := store.MutateMemory(writerCtx(primeAgent), saveMutation(fmt.Sprintf("fold-%d", i)))
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, saved.Memory.ID)
	}
	owner := NewIndexService(ctx, store)
	run, err := owner.StartIndex(writerCtx(primeAgent), seam.PalaceIndexStart{CommandID: "fold-1", Database: "main", Mode: "all"})
	if err != nil || run.Total != len(ids) {
		t.Fatalf("start = %+v, %v", run, err)
	}
	if settled := waitIndexRunSettled(t, owner, run.RunID); settled.State != seam.PalaceIndexState(indexStateCompleted) {
		t.Fatalf("run settled as %+v", settled)
	}

	// The journal stayed far under the 16 MiB floor, so only the run's end can
	// have scheduled this fold.
	deadline := time.Now().Add(10 * time.Second)
	for {
		hold := store.lockFor("test", "main")
		p := store.published["main"]
		frames, bytes, inFlight := p.stateFrames, p.digests.journalBytes, store.ckpt.inFlight["main"]
		hold.unlock()
		if bytes > checkpointWALFloor {
			t.Fatalf("journal grew to %d bytes, past the floor: the wal_size trigger could have folded it", bytes)
		}
		if frames == 0 && !inFlight {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("journal still holds %d state frames (%d bytes) after the run ended", frames, bytes)
		}
		time.Sleep(10 * time.Millisecond)
	}
	f, err := os.Open(journalPath(dir, "main"))
	if err != nil {
		t.Fatal(err)
	}
	scan, err := scanJournalStateFrames(f)
	f.Close()
	if err != nil || scan.StateFrames != 0 {
		t.Fatalf("journal on disk holds %d state frames: %v", scan.StateFrames, err)
	}

	// Close has nothing left to fold, and a reopen has the vectors from the
	// snapshot alone.
	owner.Close()
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := Open(ctx, dir, "main", slog.Default())
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	waitOpenSweep(t, reopened)
	for _, id := range ids {
		memory, err := reopened.Get(ctx, "main", id)
		if err != nil || len(memory.Vector) == 0 {
			t.Fatalf("memory %d after reopen: vector=%d err=%v", id, len(memory.Vector), err)
		}
	}
}

// A service that is closing schedules no fold: the shutdown would cut it short.
func TestIndexRunEndSkipsTheFoldWhenTheServiceIsClosing(t *testing.T) {
	ctx := context.Background()
	store, err := Open(ctx, t.TempDir(), "main", slog.Default())
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	waitOpenSweep(t, store)
	owner := NewIndexService(ctx, store)
	owner.Close()
	hold := store.lockFor("test", "main")
	p := store.published["main"]
	p.stateFrames++ // as if a run had left a state frame
	hold.unlock()
	owner.foldJournalAfterRun("main")
	hold = store.lockFor("test", "main")
	inFlight := store.ckpt.inFlight["main"]
	p.stateFrames--
	hold.unlock()
	if inFlight {
		t.Fatal("a closing index service scheduled a fold")
	}
}

// holdOffRunFolds keeps every background checkpoint of dbs from starting for
// an hour, as a failed one's retry delay does, for a fixture that needs the
// state frames an index run writes to stay in the journal.
func holdOffRunFolds(store *Store, dbs ...string) {
	hold := store.lockFor("test", "")
	defer hold.unlock()
	if store.ckpt.retryAfter == nil {
		store.ckpt.retryAfter = map[string]time.Time{}
	}
	for _, db := range dbs {
		store.ckpt.retryAfter[db] = time.Now().Add(time.Hour)
	}
}
