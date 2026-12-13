package palace

// whiff_occurrence_test.go — Gormlin-native. The occurrence_of promotion
// (whiff_occurrence.go) against a real Store: memories, stored occurrence_of
// edges written through the same MutateGraph path the palace_graph link action
// calls, and one ViewSet the run reads exactly as a real run does.

import (
	"context"
	"fmt"
	"log/slog"
	"math"
	"testing"
	"time"

	"github.com/jeffpierce/gormlin/internal/seam"
)

type occurrenceFixture struct {
	store *Store
	ctx   context.Context
	log   *slog.Logger
	logs  *whiffLogRecords
}

// newOccurrenceFixture opens database "main" with one note per subject, in
// order, so memory ids are 1..len(subjects).
func newOccurrenceFixture(t *testing.T, subjects ...string) *occurrenceFixture {
	t.Helper()
	ctx := context.Background()
	logs := &whiffLogRecords{}
	log := slog.New(logs)
	store, err := Open(ctx, t.TempDir(), "main", log)
	if err != nil {
		t.Fatal(err)
	}
	for i, subject := range subjects {
		if _, err := store.MutateMemory(ctx, seam.PalaceMemoryMutation{CommandID: fmt.Sprintf("occ-seed-%d", i),
			Database: "main", Action: "save",
			Memory: seam.PalaceMemory{MemoryType: "note", Subject: subject, Content: subject + " body"}}); err != nil {
			t.Fatalf("seed %q: %v", subject, err)
		}
	}
	return &occurrenceFixture{store: store, ctx: ctx, log: log, logs: logs}
}

// setCreatedAt pins one memory's time before any View is acquired, so the
// occurrence weight's age is deterministic.
func (f *occurrenceFixture) setCreatedAt(t *testing.T, id int64, at time.Time) {
	t.Helper()
	f.store.mu.Lock()
	defer f.store.mu.Unlock()
	engine, err := f.store.readExistingEngineLocked("main")
	if err != nil {
		t.Fatal(err)
	}
	memory := engine.Memories[id]
	if memory == nil {
		t.Fatalf("memory %d missing", id)
	}
	memory.CreatedAt, memory.UpdatedAt = at, at
	if err := f.store.saveSnapshotLocked("main"); err != nil {
		t.Fatal(err)
	}
}

// link writes one occurrence_of edge the way the palace_graph link action
// does: Store.MutateGraph, semantic class, strength 1.
func (f *occurrenceFixture) link(t *testing.T, from, to int64) seam.PalaceGraphReceipt {
	t.Helper()
	strength := 1.0
	receipt, err := f.store.MutateGraph(f.ctx, seam.PalaceGraphMutation{CommandID: fmt.Sprintf("occ-link-%d-%d", from, to),
		Database: "main", Action: "link", SourceID: from, TargetID: to,
		RelationType: string(RelationOccurrenceOf), Strength: &strength})
	if err != nil {
		t.Fatalf("link %d>%d: %v", from, to, err)
	}
	return receipt
}

// run builds one whiffRun over a fresh ViewSet with the given rank evidence.
func (f *occurrenceFixture) run(t *testing.T, now time.Time, ranks map[int64]float64) *whiffRun {
	t.Helper()
	views, err := f.store.AcquireViews(f.ctx, []string{"main"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(views.Release)
	run := &whiffRun{ctx: f.ctx, log: f.log, set: views, claims: map[string][]ClassedSemanticEdge{},
		claimFailures: map[string]bool{}, ranks: map[whiffCandidateKey]whiffRankEvidence{},
		clock: func() time.Time { return now }}
	for id, score := range ranks {
		run.ranks[whiffCandidateKey{database: "main", memoryID: id}] = whiffRankEvidence{score: score, weight: 1, penalty: 1}
	}
	return run
}

func occurrenceCandidate(id int64, subject string, score float64) WhiffCandidate {
	return WhiffCandidate{Database: "main", MemoryID: id, Subject: subject, Body: subject + " body",
		Score: score, Arm: WhiffArmDense, MatchedFields: []string{"subject"}}
}

// (a) A qualifying occurrence is shown as its ur-memory, with MatchedVia
// naming the occurrence; the occurrence itself is not shown.
func TestWhiffOccurrencePromotesToUrMemory(t *testing.T) {
	f := newOccurrenceFixture(t, "keep the deploy behind a flag", "one more deploy-flag lesson")
	now := time.Date(2026, 12, 13, 9, 0, 0, 0, time.UTC)
	f.setCreatedAt(t, 1, now)
	f.setCreatedAt(t, 2, now)
	f.link(t, 2, 1)
	run := f.run(t, now, map[int64]float64{2: 0.9})

	pipeline := NewWhiffPipeline(WhiffPipelineConfig{Databases: []string{"main"}, Log: f.log})
	kept := pipeline.finalize(run, []WhiffCandidate{occurrenceCandidate(2, "one more deploy-flag lesson", 0.9)})

	if len(kept) != 1 || kept[0].MemoryID != 1 {
		t.Fatalf("kept = %+v, want exactly ur-memory main:1", kept)
	}
	if kept[0].Subject != "keep the deploy behind a flag" || kept[0].MatchedVia != "main:2" {
		t.Fatalf("promoted hit = %+v, want the ur-memory subject with MatchedVia main:2", kept[0])
	}
	if got, want := run.rankOf(kept[0]), 0.9*(1+whiffOccurrenceStep); math.Abs(got-want) > 1e-9 {
		t.Fatalf("rank = %v, want the occurrence's admitted 0.9 times one occurrence %v", got, want)
	}
	payload := PackWhiffPayload(kept)
	if len(payload.Hits) != 1 || payload.Hits[0].MemoryID != 1 || payload.Hits[0].MatchedVia != "main:2" {
		t.Fatalf("payload hits = %+v, want main:1 carrying MatchedVia main:2", payload.Hits)
	}
	if records := f.logs.matching(nil, "whiff_occurrence_promoted"); len(records) != 1 ||
		records[0].attrs["ur_id"] != "1" || records[0].attrs["occurrence_id"] != "2" || records[0].attrs["occurrences"] != "1" {
		t.Fatalf("promotion receipts = %v, want one naming occurrence 2 and ur 1", records)
	}
}

// (b) Two occurrences of one ur-memory collapse to one hit, best rank first.
func TestWhiffOccurrenceCollapsesToOneHit(t *testing.T) {
	f := newOccurrenceFixture(t, "the lesson", "first repeat", "second repeat")
	now := time.Date(2026, 12, 13, 9, 0, 0, 0, time.UTC)
	for _, id := range []int64{1, 2, 3} {
		f.setCreatedAt(t, id, now)
	}
	f.link(t, 2, 1)
	f.link(t, 3, 1)
	run := f.run(t, now, map[int64]float64{2: 0.8, 3: 0.9})

	promoted := run.promoteOccurrences([]WhiffCandidate{occurrenceCandidate(2, "first repeat", 0.8),
		occurrenceCandidate(3, "second repeat", 0.9)})

	if len(promoted) != 1 || promoted[0].MemoryID != 1 {
		t.Fatalf("promoted = %+v, want one ur-memory hit", promoted)
	}
	if want := "main:3,main:2"; promoted[0].MatchedVia != want {
		t.Fatalf("MatchedVia = %q, want %q (best rank first)", promoted[0].MatchedVia, want)
	}
	if got, want := run.rankOf(promoted[0]), 0.9*(1+0.25*2); math.Abs(got-want) > 1e-9 {
		t.Fatalf("rank = %v, want %v (best evidence times two fresh occurrences)", got, want)
	}
	if got := run.budget.hits.OccurrencesPromoted; got != 2 {
		t.Fatalf("OccurrencesPromoted = %d, want 2", got)
	}
}

// (c) A ur-memory with three recent occurrences outranks an otherwise-equal
// memory with none, and the weight never exceeds its cap.
func TestWhiffOccurrenceWeightLiftsAndCaps(t *testing.T) {
	subjects := []string{"the lesson", "repeat one", "repeat two", "repeat three", "one-off memory"}
	for i := 0; i < 9; i++ {
		subjects = append(subjects, fmt.Sprintf("capped repeat %d", i))
	}
	subjects = append(subjects, "capped ur")
	f := newOccurrenceFixture(t, subjects...)
	now := time.Date(2026, 12, 13, 9, 0, 0, 0, time.UTC)
	for id := int64(1); id <= int64(len(subjects)); id++ {
		f.setCreatedAt(t, id, now)
	}
	for _, id := range []int64{2, 3, 4} {
		f.link(t, id, 1)
	}
	cappedUR := int64(len(subjects))
	for id := int64(6); id < cappedUR; id++ {
		f.link(t, id, cappedUR)
	}
	run := f.run(t, now, map[int64]float64{2: 0.9, 5: 0.9})

	promoted := run.promoteOccurrences([]WhiffCandidate{occurrenceCandidate(2, "repeat one", 0.9),
		occurrenceCandidate(5, "one-off memory", 0.9)})
	run.orderWhiffSurvivors(promoted)

	if len(promoted) != 2 || promoted[0].MemoryID != 1 {
		t.Fatalf("ordered = %+v, want the three-occurrence ur-memory first", promoted)
	}
	if got, want := run.rankOf(promoted[0]), 0.9*(1+0.25*3); math.Abs(got-want) > 1e-9 {
		t.Fatalf("ur rank = %v, want %v", got, want)
	}
	if got := run.rankOf(promoted[1]); got != 0.9 {
		t.Fatalf("one-off rank = %v, want its own 0.9", got)
	}
	if weight, used := run.occurrenceWeight("main", cappedUR); weight != whiffOccurrenceCap || used != 9 {
		t.Fatalf("weight with %d occurrences = %v, want the %v cap", used, weight, whiffOccurrenceCap)
	}
}

// (d) An archived ur-memory leaves the occurrence exactly as it was.
func TestWhiffOccurrenceArchivedURKeepsOccurrence(t *testing.T) {
	f := newOccurrenceFixture(t, "the lesson", "a repeat")
	now := time.Date(2026, 12, 13, 9, 0, 0, 0, time.UTC)
	f.setCreatedAt(t, 1, now)
	f.setCreatedAt(t, 2, now)
	if _, err := f.store.MutateMemory(f.ctx, seam.PalaceMemoryMutation{CommandID: "occ-archive-url",
		Database: "main", Action: "save",
		Memory: seam.PalaceMemory{ID: 1, MemoryType: "note", Subject: "the lesson", Content: "the lesson body", Archived: true}}); err != nil {
		t.Fatal(err)
	}
	f.link(t, 2, 1)
	run := f.run(t, now, map[int64]float64{2: 0.9})

	promoted := run.promoteOccurrences([]WhiffCandidate{occurrenceCandidate(2, "a repeat", 0.9)})

	if len(promoted) != 1 || promoted[0].MemoryID != 2 || promoted[0].MatchedVia != "" {
		t.Fatalf("promoted = %+v, want the occurrence unchanged", promoted)
	}
	if records := f.logs.matching(nil, "whiff_occurrence_kept"); len(records) != 1 || records[0].attrs["cause"] != "ur_archived" {
		t.Fatalf("kept receipts = %v, want one with cause ur_archived", records)
	}
}

// (e) A memory with no occurrence_of edges behaves exactly as before.
func TestWhiffOccurrenceLeavesPlainMemoriesAlone(t *testing.T) {
	f := newOccurrenceFixture(t, "plain one", "plain two")
	now := time.Date(2026, 12, 13, 9, 0, 0, 0, time.UTC)
	f.setCreatedAt(t, 1, now)
	f.setCreatedAt(t, 2, now)
	run := f.run(t, now, map[int64]float64{1: 0.7, 2: 0.8})
	before := map[whiffCandidateKey]float64{}
	for key, evidence := range run.ranks {
		before[key] = evidence.score
	}

	promoted := run.promoteOccurrences([]WhiffCandidate{occurrenceCandidate(1, "plain one", 0.7),
		occurrenceCandidate(2, "plain two", 0.8)})

	if len(promoted) != 2 || promoted[0].MemoryID != 1 || promoted[1].MemoryID != 2 {
		t.Fatalf("promoted = %+v, want both memories in their original order", promoted)
	}
	wantSubjects := []string{"plain one", "plain two"}
	for i, candidate := range promoted {
		if candidate.MatchedVia != "" || candidate.Subject != wantSubjects[i] {
			t.Fatalf("candidate %+v changed", candidate)
		}
	}
	for key, score := range before {
		if got := run.ranks[key].score; got != score {
			t.Fatalf("rank for %+v = %v, want unchanged %v", key, got, score)
		}
	}
}

// (f) occurrence_of is a registered active relation, and the graph link path
// accepts it.
func TestWhiffOccurrenceRelationLinks(t *testing.T) {
	definition, err := LookupRelationType(RelationOccurrenceOf)
	if err != nil {
		t.Fatal(err)
	}
	if definition.Status != RelationStatusActive || definition.Direction != RelationDirectionDirected ||
		definition.Inverse != "has_occurrence" || definition.Classification != RelationClassificationNeutral {
		t.Fatalf("registry row = %+v, want active directed neutral with inverse has_occurrence", definition)
	}
	f := newOccurrenceFixture(t, "the lesson", "a repeat")
	receipt := f.link(t, 2, 1)
	if receipt.Added != 1 || receipt.AlreadyPresent {
		t.Fatalf("link receipt = %+v, want one edge added", receipt)
	}
	again := f.link(t, 2, 1)
	if !again.AlreadyPresent {
		t.Fatalf("second link receipt = %+v, want already_present", again)
	}
	view, err := f.store.AcquireView(f.ctx, "main")
	if err != nil {
		t.Fatal(err)
	}
	defer view.Release()
	edges := view.OutEdges(2)
	if len(edges) != 1 || edges[0].TargetID != 1 || edges[0].RelationType != RelationOccurrenceOf || edges[0].Class != EdgeClassSemantic {
		t.Fatalf("stored edges = %+v, want one semantic occurrence_of edge 2>1", edges)
	}
}
