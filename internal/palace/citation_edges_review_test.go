package palace

// citation_edges_review_test.go - review round 3 (gormlin_bugs:518 ruling) on
// the real store in temp dirs: a db:id inside a URL is no citation (G4);
// Store.Set and Store.Delete keep citation edges like MutateMemory (G5); the
// retry loop stops when its store closes (G6); a sweep that completes moves
// the persisted clean point even when it changed nothing (G7). Each failed on
// 8a0a8cd3f.

import (
	"bytes"
	"context"
	"encoding/gob"
	"log/slog"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jeffpierce/gormlin/internal/seam"
)

const citationURLText = "see https://example.com/prime:1 and https://example.com/x/vault:1?q=1 but prose vault:1"

func TestCitationExtractorsSkipRefsInsideURLs(t *testing.T) {
	want := []MemoryRef{{Database: "vault", ID: 1}}
	if got := ExtractMemoryRefs(citationURLText, knownDBs("prime", "vault")); !reflect.DeepEqual(got, want) {
		t.Fatalf("ExtractMemoryRefs = %+v, want only the prose vault:1", got)
	}
	ctx := context.Background()
	m, err := newCitationMatcher(ctx, []string{"prime", "vault"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := m.extract(ctx, citationURLText, nil); err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("matcher extract = %+v, %v; want only the prose vault:1 (drift must agree with the edges)", got, err)
	}
}

func TestCitationEdgesNotWrittenForURLs(t *testing.T) {
	ctx, store, _ := citationEdgeStore(t, slog.Default())
	saved := citationSaveMemory(t, ctx, store, "url", "prime", 0, "", "links", "see https://example.com/prime:1 and https://example.com/x/vault:1?q=1")
	if got := saved.CitationEdges; got == nil || got.Added != 0 || got.Outcome != seam.PalaceCitationEdgesUnchanged {
		t.Fatalf("save receipt = %+v, want added 0, unchanged", got)
	}
	if citations, _ := citationEdgeRows(t, ctx, store, "prime", saved.Memory.ID); len(citations) != 0 {
		t.Fatalf("citation rows from URLs: %v, want none", citations)
	}
}

func TestStoreSetAndDeleteKeepCitationEdges(t *testing.T) {
	ctx, store, dir := citationEdgeStore(t, slog.Default())
	set, err := store.Set(ctx, "prime", seam.PalaceMemory{MemoryType: "note", Subject: "cites prime:1", Content: "and vault:1"})
	if err != nil {
		t.Fatal(err)
	}
	if citations, _ := citationEdgeRows(t, ctx, store, "prime", set.ID); strings.Join(citations, ",") != "prime:1,vault:1" {
		t.Fatalf("after Set: citations %v, want [prime:1 vault:1]", citations)
	}
	set.Content = "no cross ref now"
	if _, err := store.Set(ctx, "prime", set); err != nil {
		t.Fatal(err)
	}
	if citations, _ := citationEdgeRows(t, ctx, store, "prime", set.ID); strings.Join(citations, ",") != "prime:1" {
		t.Fatalf("after Set dropped vault:1: citations %v, want [prime:1]", citations)
	}
	reopened, err := Open(ctx, dir, "prime", slog.Default())
	if err != nil {
		t.Fatal(err)
	}
	waitOpenSweep(t, reopened)
	t.Cleanup(func() { _ = reopened.Close() })
	if citations, _ := citationEdgeRows(t, ctx, reopened, "prime", set.ID); strings.Join(citations, ",") != "prime:1" {
		t.Fatalf("after reopen: citations %v, want [prime:1] (same-db row rides in the Set journal frame)", citations)
	}
	into, err := reopened.Set(ctx, "vault", seam.PalaceMemory{MemoryType: "note", Subject: "cites prime:" + itoa(set.ID), Content: "body"})
	if err != nil {
		t.Fatal(err)
	}
	if err := reopened.Delete(ctx, "prime", set.ID); err != nil {
		t.Fatal(err)
	}
	if citations, _ := citationEdgeRows(t, ctx, reopened, "prime", set.ID); len(citations) != 0 {
		t.Fatalf("after Delete: citations from the deleted source %v, want none", citations)
	}
	if citations, _ := citationEdgeRows(t, ctx, reopened, "vault", into.ID); len(citations) != 0 {
		t.Fatalf("after Delete: crosslink into the deleted memory %v, want none", citations)
	}
	drift, err := NewCitationsService(reopened, nil).QueryCitations(ctx, seam.PalaceCitationsQuery{Action: "drift", Databases: []string{"prime", "vault"}})
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range drift.Drift {
		if len(row.Missing) != 0 || len(row.Extra) != 0 {
			t.Fatalf("drift after Set/Delete = %+v, want clean", drift.Drift)
		}
	}
}

func TestCitationRetryLoopStopsWhenStoreCloses(t *testing.T) {
	var logs bytes.Buffer
	log := slog.New(slog.NewTextHandler(&logs, nil))
	prior := citationRetryDelay
	citationRetryDelay = func(int) time.Duration { return time.Hour }
	t.Cleanup(func() { citationRetryDelay = prior })
	ctx, store, dir := citationEdgeStore(t, log)
	vault := filepath.Join(dir, "vault.gob")
	if err := os.Rename(vault, vault+".away"); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Rename(vault+".away", vault) })
	if got := citationSaveMemory(t, ctx, store, "src", "prime", 0, "", "cites vault:1", "body").CitationEdges; got == nil || got.Outcome != seam.PalaceCitationEdgesPending {
		t.Fatalf("save receipt = %+v, want pending", got)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		store.mu.Lock()
		running := store.cite.running
		store.mu.Unlock()
		if !running {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("retry loop still running 5s after Close")
		}
		time.Sleep(10 * time.Millisecond)
	}
	if !strings.Contains(logs.String(), "retry stopped: store closed") {
		t.Fatalf("no stop line in log:\n%s", logs.String())
	}
}

func TestCitationSweepAdvancesCleanPointWhenUnchanged(t *testing.T) {
	var logs bytes.Buffer
	log := slog.New(slog.NewTextHandler(&logs, nil))
	_, _, dir := citationEdgeStore(t, log)
	before := citationCatalogCleanAt(t, dir)
	time.Sleep(20 * time.Millisecond)
	reopened, err := Open(context.Background(), dir, "prime", log)
	if err != nil {
		t.Fatal(err)
	}
	waitOpenSweep(t, reopened)
	t.Cleanup(func() { _ = reopened.Close() })
	if !strings.Contains(logs.String(), "edge_write_outcome=unchanged") {
		t.Fatalf("want an unchanged sweep receipt:\n%s", logs.String())
	}
	if after := citationCatalogCleanAt(t, dir); !after.After(before) {
		t.Fatalf("persisted clean point %s after an unchanged sweep, want later than %s", after, before)
	}
}

func citationCatalogCleanAt(t *testing.T, dir string) time.Time {
	t.Helper()
	f, err := os.Open(filepath.Join(dir, "_gormlin-meta.gob"))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	var snap catalogSnapshot
	if err := gob.NewDecoder(f).Decode(&snap); err != nil {
		t.Fatal(err)
	}
	if snap.CitationCleanAt.IsZero() {
		t.Fatal("catalog has no clean point")
	}
	return snap.CitationCleanAt
}
