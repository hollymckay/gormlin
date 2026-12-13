package palace

// citation_edges_round4_test.go - review round 4 (gormlin_bugs:518 retry_at
// ruling) on the real store in temp dirs: a "://" AFTER a citation in the same
// token does not hide it (G4b); an idle boot neither sweeps nor rewrites the
// catalog (G7b); the four snapshot-persisted memory writes keep citation
// edges like save/Set/Delete (G8). Each failed on 13b1c10d1.

import (
	"bytes"
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/jeffpierce/gormlin/internal/seam"
)

func TestCitationURLOnlyBeforeTheMatchHidesIt(t *testing.T) {
	ctx := context.Background()
	m, err := newCitationMatcher(ctx, []string{"prime", "vault"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	one := []MemoryRef{{Database: "prime", ID: 1}}
	for text, want := range map[string][]MemoryRef{
		"prime:1,https://x.y/z":                     one,
		"[prime:1](https://x.y/z)":                  one,
		"see prime:1 (https://x.y/z)":               one,
		"https://example.com/prime:1":               nil,
		"https://example.com/x/vault:1?q=1":         nil,
		"[link](https://example.com/prime:1),done.": nil,
	} {
		if got := ExtractMemoryRefs(text, knownDBs("prime", "vault")); !reflect.DeepEqual(got, want) {
			t.Errorf("ExtractMemoryRefs(%q) = %+v, want %+v", text, got, want)
		}
		got, err := m.extract(ctx, text, nil)
		if err != nil || !reflect.DeepEqual(got, want) {
			t.Errorf("matcher extract(%q) = %+v, %v; want %+v (drift must agree with the edges)", text, got, err, want)
		}
	}
	ctxw, store, _ := citationEdgeStore(t, slog.Default())
	saved := citationSaveMemory(t, ctxw, store, "trail", "prime", 0, "", "url tail", "prime:1,https://x.y/z and [vault:1](https://x.y/z)")
	if got := saved.CitationEdges; got == nil || got.Added != 2 {
		t.Fatalf("save receipt = %+v, want added 2", got)
	}
	if citations, _ := citationEdgeRows(t, ctxw, store, "prime", saved.Memory.ID); strings.Join(citations, ",") != "prime:1,vault:1" {
		t.Fatalf("citations %v, want [prime:1 vault:1]", citations)
	}
}

func TestCitationIdleBootDoesNotSweepOrRewriteCatalog(t *testing.T) {
	var logs bytes.Buffer
	log := slog.New(slog.NewTextHandler(&logs, nil))
	_, store, dir := citationEdgeStore(t, log)
	_ = store.Close()
	second, err := Open(context.Background(), dir, "prime", log) // writes since the clean point: a real sweep
	if err != nil {
		t.Fatal(err)
	}
	waitOpenSweep(t, second)
	_ = second.Close()
	catalog := filepath.Join(dir, "_gormlin-meta.gob")
	beforeBytes, _ := os.ReadFile(catalog)
	beforeInfo, err := os.Stat(catalog)
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(50 * time.Millisecond)
	logs.Reset()
	third, err := Open(context.Background(), dir, "prime", log)
	if err != nil {
		t.Fatal(err)
	}
	waitOpenSweep(t, third)
	t.Cleanup(func() { _ = third.Close() })
	if !strings.Contains(logs.String(), "edge_write_outcome=idle") || !strings.Contains(logs.String(), "databases_scanned=0") {
		t.Fatalf("want an idle sweep receipt:\n%s", logs.String())
	}
	afterBytes, _ := os.ReadFile(catalog)
	afterInfo, err := os.Stat(catalog)
	if err != nil {
		t.Fatal(err)
	}
	if !afterInfo.ModTime().Equal(beforeInfo.ModTime()) || !bytes.Equal(afterBytes, beforeBytes) {
		t.Fatalf("idle boot rewrote the catalog: mtime %s -> %s, bytes equal %v", beforeInfo.ModTime(), afterInfo.ModTime(), bytes.Equal(afterBytes, beforeBytes))
	}
}

func sortedCitations(t *testing.T, ctx context.Context, store *Store, database string, id int64) string {
	t.Helper()
	citations, _ := citationEdgeRows(t, ctx, store, database, id)
	sort.Strings(citations)
	return strings.Join(citations, ",")
}

func TestCitationEdgesFollowAgentBundleAndRetireRestore(t *testing.T) {
	ctx, store, _ := citationEdgeStore(t, slog.Default())
	if err := store.EnsureAgentsDatabase(ctx); err != nil {
		t.Fatal(err)
	}
	other, err := store.Set(ctx, AgentsDatabase, seam.PalaceMemory{MemoryType: "note", Subject: "agents note", Content: "body"})
	if err != nil {
		t.Fatal(err)
	}
	const id = "agent:cite:main"
	def := seam.PalaceMemory{MemoryType: "agent_def", Subject: id, Content: "name: \"Cite\"\nenabled: true\nstanding: true\n"}
	_, refs, err := store.SaveAgentEntries(ctx, def, map[string]string{"soul": "soul cites prime:1, vault:1 and agents:" + itoa(other.ID)}, "")
	if err != nil {
		t.Fatal(err)
	}
	want := "agents:" + itoa(other.ID) + ",prime:1,vault:1"
	if got := sortedCitations(t, ctx, store, AgentsDatabase, refs["soul"]); got != want {
		t.Fatalf("after SaveAgentEntries: soul citations %q, want %q", got, want)
	}
	if _, err := store.ArchiveStandingAgent(ctx, id); err != nil {
		t.Fatal(err)
	}
	if got := sortedCitations(t, ctx, store, AgentsDatabase, refs["soul"]); got != "" {
		t.Fatalf("after retire: soul citations %q, want none", got)
	}
	if _, err := store.UnarchiveStandingAgent(ctx, id); err != nil {
		t.Fatal(err)
	}
	if got := sortedCitations(t, ctx, store, AgentsDatabase, refs["soul"]); got != want {
		t.Fatalf("after restore: soul citations %q, want %q", got, want)
	}
}

func TestCitationEdgesFollowAnswerImportAndRepairSubjects(t *testing.T) {
	ctx, store, _ := citationEdgeStore(t, slog.Default())
	in := seam.PalaceAnswerImport{Source: seam.RetainedAnswerSource{PrincipalID: "p", ConversationID: "c", OperationID: "o", MessageID: "m"},
		Subject: browserAnswerSubject, Content: "the answer cites prime:1 and vault:1", ObservedURL: "https://example.com/chat"}
	in.SourceKey, in.PayloadDigest = answerSourceKey(in.Source), answerPayloadDigest(in)
	receipt, err := store.ImportAnswer(ctx, "prime", in)
	if err != nil {
		t.Fatal(err)
	}
	if got := sortedCitations(t, ctx, store, "prime", receipt.MemoryID); got != "prime:1,vault:1" {
		t.Fatalf("after ImportAnswer: citations %q, want prime:1,vault:1", got)
	}

	empty := citationSaveMemory(t, ctx, store, "empty", "prime", 0, "", "", "untitled note cites vault:1 and prime:1")
	stripCitationEdges(t, store) // as written by a build without citation edges
	if got := sortedCitations(t, ctx, store, "prime", empty.Memory.ID); got != "" {
		t.Fatalf("after strip: %q, want none", got)
	}
	service := NewMaintenanceService(store, nil, nil, slog.New(slog.DiscardHandler))
	repaired, err := service.RepairPalace(ctx, seam.PalaceMaintenanceRepairRequest{Database: "prime", Action: seam.PalaceMaintenanceActionRepairSubjects})
	if err != nil || repaired.Repaired != 1 {
		t.Fatalf("repair = %+v, %v; want one repaired", repaired, err)
	}
	if got := sortedCitations(t, ctx, store, "prime", empty.Memory.ID); got != "prime:1,vault:1" {
		t.Fatalf("after repair_subjects: citations %q, want prime:1,vault:1", got)
	}
}
