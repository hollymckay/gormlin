package toolface

// occurrence_on_save_test.go — the save-time occurrence check, driven directly
// through the decorator with fakes for the three services it reads and writes.
// The real store, recall pipeline and graph snapshot are exercised by the
// witness run against a palace copy; what these tests pin is the decision the
// decorator makes from the evidence it is handed.

import (
	"context"
	"errors"
	"testing"

	"github.com/jeffpierce/gormlin/internal/seam"
)

const occNewID = 41

type occInner struct {
	mutations []seam.PalaceMemoryMutation
	err       error
}

func (f *occInner) QueryMemories(_ context.Context, q seam.PalaceMemoryQuery) (seam.PalaceMemoryPage, error) {
	return seam.PalaceMemoryPage{Database: q.Database}, nil
}

func (f *occInner) ReadMemory(_ context.Context, _ string, id int64) (seam.PalaceMemory, error) {
	return seam.PalaceMemory{ID: id}, nil
}

func (f *occInner) MutateMemory(_ context.Context, in seam.PalaceMemoryMutation) (seam.PalaceMemoryReceipt, error) {
	f.mutations = append(f.mutations, in)
	if f.err != nil {
		return seam.PalaceMemoryReceipt{}, f.err
	}
	memory := in.Memory
	if memory.ID == 0 {
		memory.ID = occNewID
	}
	return seam.PalaceMemoryReceipt{
		CommandID: in.CommandID, Database: in.Database, Action: in.Action,
		Memory: memory, SavedAt: "2026-12-13T00:00:00Z",
	}, nil
}

type occRecall struct {
	results []seam.PalaceRecallItem
	err     error
	calls   int
	last    seam.PalaceRecallSingleRequest
}

func (f *occRecall) RecallSingle(_ context.Context, in seam.PalaceRecallSingleRequest) (seam.PalaceRecallPage, error) {
	f.calls++
	f.last = in
	if f.err != nil {
		return seam.PalaceRecallPage{}, f.err
	}
	return seam.PalaceRecallPage{Results: f.results, Count: len(f.results)}, nil
}

func (f *occRecall) RecallMany(context.Context, seam.PalaceRecallManyRequest) (seam.PalaceRecallPage, error) {
	return seam.PalaceRecallPage{}, nil
}

type occGraphWriter struct {
	links []seam.PalaceGraphMutation
	err   error
}

func (f *occGraphWriter) MutateGraph(_ context.Context, in seam.PalaceGraphMutation) (seam.PalaceGraphReceipt, error) {
	f.links = append(f.links, in)
	if f.err != nil {
		return seam.PalaceGraphReceipt{}, f.err
	}
	return seam.PalaceGraphReceipt{
		CommandID: in.CommandID, Database: in.Database, Action: in.Action,
		SourceID: in.SourceID, TargetID: in.TargetID, RelationType: in.RelationType, Added: 1,
	}, nil
}

type occGraphReader struct {
	page seam.PalaceGraphPage
	err  error
}

func (f *occGraphReader) QueryGraph(context.Context, seam.PalaceGraphQuery) (seam.PalaceGraphPage, error) {
	if f.err != nil {
		return seam.PalaceGraphPage{}, f.err
	}
	return f.page, nil
}

func occItem(id int64, memoryType string, lexical bool, dense float64) seam.PalaceRecallItem {
	evidence := &seam.PalaceRecallEvidence{DenseRawCosine: dense}
	if lexical {
		evidence.BM25FMatchedFields = []string{"subject"}
	}
	return seam.PalaceRecallItem{
		Memory:   seam.PalaceMemorySummary{ID: id, Subject: "earlier lesson", MemoryType: memoryType},
		Evidence: evidence,
	}
}

func occSave() seam.PalaceMemoryMutation {
	return seam.PalaceMemoryMutation{
		CommandID: "cmd-save-1", Database: "personal", Action: seam.PalaceMemorySave,
		Memory: seam.PalaceMemory{
			MemoryType: "lesson", Subject: "Vet the plan before building",
			Content: "Check the brief's premises against the code first.",
		},
	}
}

func occRun(t *testing.T, recall *occRecall, graph *occGraphWriter, read seam.PalaceGraphService, mutation seam.PalaceMemoryMutation) seam.PalaceMemoryReceipt {
	t.Helper()
	service := newOccurrenceOnSave(&occInner{}, recall, graph, read)
	receipt, err := service.MutateMemory(context.Background(), mutation)
	if err != nil {
		t.Fatalf("MutateMemory returned an error the save must never gain: %v", err)
	}
	return receipt
}

// (a) Both arms agree on one memory: link it, and never link the new memory to
// itself even when recall hands it back first.
func TestOccurrenceOnSaveLinksAgreeingCandidate(t *testing.T) {
	recall := &occRecall{results: []seam.PalaceRecallItem{
		occItem(occNewID, "lesson", true, 0.99),
		occItem(77, "lesson", true, 0.81),
		occItem(78, "lesson", true, 0.40),
	}}
	graph := &occGraphWriter{}
	receipt := occRun(t, recall, graph, nil, occSave())

	occurrence := receipt.Occurrence
	if occurrence == nil || occurrence.Outcome != occurrenceLinked {
		t.Fatalf("occurrence = %+v, want outcome %q", occurrence, occurrenceLinked)
	}
	if occurrence.LinkedTo == nil || occurrence.LinkedTo.MemoryID != 77 {
		t.Fatalf("linked_to = %+v, want memory 77", occurrence.LinkedTo)
	}
	if !occurrence.LinkedTo.Lexical || occurrence.LinkedTo.DenseCosine != 0.81 || occurrence.LinkedTo.MemoryType != "lesson" {
		t.Fatalf("linked_to evidence = %+v, want lexical lesson at 0.81", occurrence.LinkedTo)
	}
	if len(graph.links) != 1 {
		t.Fatalf("graph links = %d, want exactly one", len(graph.links))
	}
	link := graph.links[0]
	if link.Action != seam.PalaceGraphLink || link.SourceID != occNewID || link.TargetID != 77 {
		t.Fatalf("link = %+v, want link %d -> 77", link, occNewID)
	}
	if link.RelationType != occurrenceRelation || link.Strength == nil || *link.Strength != 1 {
		t.Fatalf("link relation/strength = %q/%v, want occurrence_of/1", link.RelationType, link.Strength)
	}
	if want := occurrenceCommandID("personal", occNewID, 77); link.CommandID != want {
		t.Fatalf("link command = %q, want %q", link.CommandID, want)
	}
	if recall.calls != 1 {
		t.Fatalf("recall calls = %d, want 1", recall.calls)
	}
	if recall.last.Database != "personal" || recall.last.Limit != occurrenceRecallLimit || recall.last.Archive != seam.PalaceArchiveActive {
		t.Fatalf("recall request = %+v, want personal/active/limit %d", recall.last, occurrenceRecallLimit)
	}
}

// (b) The top candidate's meaning arm is short of the link threshold: suggest,
// never link.
func TestOccurrenceOnSaveSuggestsBelowDenseThreshold(t *testing.T) {
	recall := &occRecall{results: []seam.PalaceRecallItem{
		occItem(77, "lesson", true, 0.66),
		occItem(78, "lesson", false, 0.61),
		occItem(79, "lesson", false, 0.10),
	}}
	graph := &occGraphWriter{}
	receipt := occRun(t, recall, graph, nil, occSave())

	occurrence := receipt.Occurrence
	if occurrence == nil || occurrence.Outcome != occurrenceSuggested {
		t.Fatalf("occurrence = %+v, want outcome %q", occurrence, occurrenceSuggested)
	}
	if occurrence.LinkedTo != nil || len(graph.links) != 0 {
		t.Fatalf("suggested wrote a link: linked_to=%+v links=%d", occurrence.LinkedTo, len(graph.links))
	}
	if len(occurrence.Possible) != 2 || occurrence.Possible[0].MemoryID != 77 || occurrence.Possible[1].MemoryID != 78 {
		t.Fatalf("possible = %+v, want memories 77 and 78 (79 has no arm)", occurrence.Possible)
	}
	if !occurrence.Possible[0].Lexical || occurrence.Possible[1].Lexical {
		t.Fatalf("possible lexical flags = %+v, want 77 lexical and 78 dense-only", occurrence.Possible)
	}
}

// (c) Both arms can agree on a memory of another kind; that is not an
// occurrence, so it is suggested only.
func TestOccurrenceOnSaveSuggestsOnTypeMismatch(t *testing.T) {
	recall := &occRecall{results: []seam.PalaceRecallItem{occItem(77, "note", true, 0.93)}}
	graph := &occGraphWriter{}
	receipt := occRun(t, recall, graph, nil, occSave())

	occurrence := receipt.Occurrence
	if occurrence == nil || occurrence.Outcome != occurrenceSuggested || occurrence.LinkedTo != nil {
		t.Fatalf("occurrence = %+v, want suggested with no link", occurrence)
	}
	if len(occurrence.Possible) != 1 || occurrence.Possible[0].MemoryType != "note" {
		t.Fatalf("possible = %+v, want the note candidate", occurrence.Possible)
	}
	if len(graph.links) != 0 {
		t.Fatalf("type mismatch wrote %d links", len(graph.links))
	}
}

// (d) Operational record types never earn an automatic edge, however well the
// arms agree.
func TestOccurrenceOnSaveNeverLinksOperationalType(t *testing.T) {
	recall := &occRecall{results: []seam.PalaceRecallItem{occItem(77, "handoff", true, 0.95)}}
	graph := &occGraphWriter{}
	mutation := occSave()
	mutation.Memory.MemoryType = "handoff"
	receipt := occRun(t, recall, graph, nil, mutation)

	occurrence := receipt.Occurrence
	if occurrence == nil || occurrence.Outcome != occurrenceSuggested || occurrence.LinkedTo != nil {
		t.Fatalf("occurrence = %+v, want suggested with no link", occurrence)
	}
	if len(graph.links) != 0 {
		t.Fatalf("handoff wrote %d links", len(graph.links))
	}
}

// (e) Recall failing never fails the save; the receipt says the check was
// unavailable and names the typed cause.
func TestOccurrenceOnSaveSurvivesRecallFailure(t *testing.T) {
	recall := &occRecall{err: seam.TypedError{
		Code: seam.CodeRouteUnavailable, UnderlyingCause: seam.UnderlyingCause{Type: "recall_unavailable"},
	}}
	graph := &occGraphWriter{}
	receipt := occRun(t, recall, graph, nil, occSave())

	if receipt.Memory.ID != occNewID {
		t.Fatalf("save receipt memory = %d, want %d", receipt.Memory.ID, occNewID)
	}
	occurrence := receipt.Occurrence
	if occurrence == nil || occurrence.Outcome != occurrenceUnavailable || occurrence.Cause != "recall_unavailable" {
		t.Fatalf("occurrence = %+v, want unavailable with the typed cause", occurrence)
	}
}

// A link failure is the same contract: the save stands, the outcome says why
// the check could not complete.
func TestOccurrenceOnSaveSurvivesLinkFailure(t *testing.T) {
	recall := &occRecall{results: []seam.PalaceRecallItem{occItem(77, "lesson", true, 0.80)}}
	graph := &occGraphWriter{err: errors.New("graph store unavailable")}
	receipt := occRun(t, recall, graph, nil, occSave())

	occurrence := receipt.Occurrence
	if occurrence == nil || occurrence.Outcome != occurrenceUnavailable || occurrence.Cause == "" {
		t.Fatalf("occurrence = %+v, want unavailable with a cause", occurrence)
	}
}

// (f) An update names the memory it changes, so no create happened: recall is
// never called and the receipt carries no occurrence.
func TestOccurrenceOnSaveSkipsUpdates(t *testing.T) {
	recall := &occRecall{results: []seam.PalaceRecallItem{occItem(77, "lesson", true, 0.90)}}
	graph := &occGraphWriter{}
	mutation := occSave()
	mutation.Memory.ID = 55
	receipt := occRun(t, recall, graph, nil, mutation)

	if recall.calls != 0 {
		t.Fatalf("recall calls = %d on an update, want 0", recall.calls)
	}
	if receipt.Occurrence != nil {
		t.Fatalf("occurrence = %+v on an update, want nil", receipt.Occurrence)
	}
}

// (g) When the agreeing candidate is itself an occurrence, the edge goes to the
// memory it is an occurrence of.
func TestOccurrenceOnSaveFollowsCandidateToItsUrMemory(t *testing.T) {
	recall := &occRecall{results: []seam.PalaceRecallItem{occItem(77, "lesson", true, 0.80)}}
	graph := &occGraphWriter{}
	read := &occGraphReader{page: seam.PalaceGraphPage{Edges: []seam.PalaceGraphEdge{
		{RelationType: "supersedes", Target: seam.PalaceGraphMemory{ID: 5}},
		{RelationType: occurrenceRelation, Target: seam.PalaceGraphMemory{ID: 55, Subject: "the ur lesson"}},
	}}}
	receipt := occRun(t, recall, graph, read, occSave())

	occurrence := receipt.Occurrence
	if occurrence == nil || occurrence.Outcome != occurrenceLinked || occurrence.LinkedTo == nil || occurrence.LinkedTo.MemoryID != 55 {
		t.Fatalf("occurrence = %+v, want linked to 55 (the candidate's ur-memory)", occurrence)
	}
	if len(graph.links) != 1 || graph.links[0].TargetID != 55 || graph.links[0].SourceID != occNewID {
		t.Fatalf("links = %+v, want %d -> 55", graph.links, occNewID)
	}
}
