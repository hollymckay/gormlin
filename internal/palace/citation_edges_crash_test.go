package palace

// citation_edges_crash_test.go - a cross-database citation edge whose catalog
// write failed is not lost when the process then ends: the next Open sweeps
// (after it returns, citation_edges_open_sweep.go) the sources written since the catalog's clean point and lands it, with no
// retry pass and no operator action. On a7c77b8c6 the pending row lived only
// in memory and the edge stayed missing after the reopen.

import (
	"bytes"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jeffpierce/gormlin/internal/seam"
)

func TestCitationCrossEdgeLostToCatalogFailureLandsOnReopen(t *testing.T) {
	var logs bytes.Buffer
	log := slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	prior := citationRetryDelay
	citationRetryDelay = func(int) time.Duration { return time.Hour } // only Open may repair it
	t.Cleanup(func() { citationRetryDelay = prior })
	ctx, store, dir := citationEdgeStore(t, log)

	// Make every catalog write fail: its temporary file name is a directory.
	block := filepath.Join(dir, "_gormlin-meta.gob.tmp")
	if err := os.Mkdir(block, 0o755); err != nil {
		t.Fatal(err)
	}
	saved := citationSaveMemory(t, ctx, store, "src", "prime", 0, "", "cites vault:1 and prime:1", "body")
	if got := saved.CitationEdges; got == nil || got.Outcome != seam.PalaceCitationEdgesPending || got.Cause != "catalog_save_failed" {
		t.Fatalf("save with the catalog unwritable: %+v, want pending catalog_save_failed", got)
	}
	// The process ends here: store is dropped without a retry pass.
	if err := os.Remove(block); err != nil {
		t.Fatal(err)
	}
	reopened, err := Open(ctx, dir, "prime", log)
	if err != nil {
		t.Fatal(err)
	}
	<-reopened.citeOpenSwept
	citations, _ := citationEdgeRows(t, ctx, reopened, "prime", saved.Memory.ID)
	if strings.Join(citations, ",") != "prime:1,vault:1" {
		t.Fatalf("after reopen: citations %v, want [prime:1 vault:1]\n%s", citations, logs.String())
	}
	if !strings.Contains(logs.String(), `msg="palace citation edges sweep"`) || !strings.Contains(logs.String(), "edge_write_outcome=applied") {
		t.Fatalf("no applied sweep receipt in log:\n%s", logs.String())
	}
	reopened.mu.Lock()
	pending, owed := len(reopened.cite.pending), !reopened.cite.sweepFrom.IsZero()
	reopened.mu.Unlock()
	if pending != 0 || owed {
		t.Fatalf("after the sweep: pending %d, sweep owed %t; want neither", pending, owed)
	}
	drift, err := NewCitationsService(reopened, nil).QueryCitations(ctx, seam.PalaceCitationsQuery{Action: "drift", Databases: []string{"prime", "vault"}})
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range drift.Drift {
		if len(row.Missing) != 0 || len(row.Extra) != 0 {
			t.Fatalf("drift after the sweep = %+v, want clean", drift.Drift)
		}
	}

	// A second reopen re-plans the same window and changes nothing.
	logs.Reset()
	again, err := Open(ctx, dir, "prime", log)
	if err != nil {
		t.Fatal(err)
	}
	<-again.citeOpenSwept
	if strings.Contains(logs.String(), "edge_write_outcome=applied") {
		t.Fatalf("second sweep changed rows:\n%s", logs.String())
	}
	if citations, _ = citationEdgeRows(t, ctx, again, "prime", saved.Memory.ID); strings.Join(citations, ",") != "prime:1,vault:1" {
		t.Fatalf("after second reopen: citations %v", citations)
	}
}

func TestCitationCrossEdgeIntoDeletedTargetSweptOnReopen(t *testing.T) {
	prior := citationRetryDelay
	citationRetryDelay = func(int) time.Duration { return time.Hour }
	t.Cleanup(func() { citationRetryDelay = prior })
	ctx, store, dir := citationEdgeStore(t, slog.Default())
	src := citationSaveMemory(t, ctx, store, "src", "prime", 0, "", "cites vault:1", "body")
	// The target's delete cannot write the catalog, then the process ends.
	block := filepath.Join(dir, "_gormlin-meta.gob.tmp")
	if err := os.Mkdir(block, 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := store.MutateMemory(ctx, seam.PalaceMemoryMutation{CommandID: "del", Database: "vault", Action: "delete", Memory: seam.PalaceMemory{ID: 1}}); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(block); err != nil {
		t.Fatal(err)
	}
	reopened, err := Open(ctx, dir, "prime", slog.Default())
	if err != nil {
		t.Fatal(err)
	}
	<-reopened.citeOpenSwept
	if citations, _ := citationEdgeRows(t, ctx, reopened, "prime", src.Memory.ID); len(citations) != 0 {
		t.Fatalf("crosslink into the deleted vault:1 after reopen: %v, want none", citations)
	}
}
