package toolface

// occurrence_on_save.go — the palace_memory save route's occurrence check.
// Gormlin-native; nothing ported.
//
// When a memory is saved it may be one more occurrence of a lesson or fact the
// Palace already holds. The approved baseline (the project lead's ruling,
// 2026-12-09 17:30 PT: the naming and the linking strategy are the baseline to
// start with) links the new memory `occurrence_of` an existing one only when
// the keyword arm and the meaning arm AGREE on the same memory; otherwise the
// save receipt lists "possibly an occurrence of X" and the saver decides. A
// wrong link costs one unlink, so the link is cheap to undo — but the saver
// must SEE what happened, which is why the receipt and the route log both
// carry the outcome.
//
// This decorator is mounted by the palace_memory entry in families_mounters.go
// only when both Recall and GraphMutation are present; the graph link path
// accepts any nonblank relation type, so the literal "occurrence_of" is a
// plain semantic edge today. The decision rules live in occurrence_evidence.go.
//
// The save itself is untouched: the inner service runs first, its error is
// returned unchanged, and every step here can only add the occurrence field to
// a receipt that already succeeded.

import (
	"context"
	"log/slog"
	"time"

	"github.com/jeffpierce/gormlin/internal/seam"
	"github.com/jeffpierce/gormlin/internal/tools/palacememory"
)

// occurrenceOnSave decorates a seam.PalaceMemoryService: a save that creates a
// memory also asks recall whether the new memory may be another occurrence of
// an existing one.
type occurrenceOnSave struct {
	inner  seam.PalaceMemoryService
	recall seam.PalaceRecallService
	graph  seam.PalaceGraphMutationService
	// graphRead is the optional read side used for the one-hop rule: when the
	// agreeing candidate is itself an occurrence, the edge goes to the memory
	// it is an occurrence of. nil links the candidate directly.
	graphRead seam.PalaceGraphService
}

func newOccurrenceOnSave(inner seam.PalaceMemoryService, recall seam.PalaceRecallService, graph seam.PalaceGraphMutationService, graphRead seam.PalaceGraphService) *occurrenceOnSave {
	return &occurrenceOnSave{inner: inner, recall: recall, graph: graph, graphRead: graphRead}
}

func (o *occurrenceOnSave) QueryMemories(ctx context.Context, query seam.PalaceMemoryQuery) (seam.PalaceMemoryPage, error) {
	return o.inner.QueryMemories(ctx, query)
}

func (o *occurrenceOnSave) ReadMemory(ctx context.Context, database string, id int64) (seam.PalaceMemory, error) {
	return o.inner.ReadMemory(ctx, database, id)
}

// Databases forwards the catalog action: the store is that catalog, and a
// decorator that hid the method would make palace_memory's `databases` action
// report unavailable on every face that also has recall and graph. A service
// that is not a catalog answers with the family's own refusal, unchanged.
func (o *occurrenceOnSave) Databases(ctx context.Context) ([]seam.PalaceDatabase, string, error) {
	if catalog, ok := o.inner.(palacememory.CatalogService); ok {
		return catalog.Databases(ctx)
	}
	return nil, "", &palacememory.Error{Code: seam.CodeRouteUnavailable, Message: "this Palace memory service cannot enumerate databases"}
}

func (o *occurrenceOnSave) MutateMemory(ctx context.Context, in seam.PalaceMemoryMutation) (seam.PalaceMemoryReceipt, error) {
	receipt, err := o.inner.MutateMemory(ctx, in)
	if err != nil {
		return receipt, err
	}
	// A create is a save that carried no memory id: edit and delete name the
	// entry they change, and copy_forward names its source. Only a create can
	// be another occurrence of something already stored.
	if in.Action != seam.PalaceMemorySave || in.Memory.ID != 0 || receipt.Memory.Archived {
		return receipt, nil
	}
	started := time.Now()
	check := o.check(ctx, receipt)
	receipt.Occurrence = check.outcome
	args := []any{"module", "palace.toolface", "receipt", true,
		"database", receipt.Database, "memory_id", receipt.Memory.ID,
		"outcome", check.outcome.Outcome, "linked_to", check.linkedTo,
		"candidates", check.candidates, "top_dense", check.topDense,
		"top_lexical", check.topLexical, "elapsed_ms", time.Since(started).Milliseconds()}
	if check.outcome.Cause != "" {
		args = append(args, "cause", check.outcome.Cause)
	}
	slog.InfoContext(ctx, "palace occurrence check", args...)
	return receipt, nil
}

// occurrenceCheck is what one save-time check observed, for the receipt and
// for the route's one log line.
type occurrenceCheck struct {
	outcome    *seam.PalaceOccurrenceOutcome
	linkedTo   int64
	candidates int
	topDense   float64
	topLexical bool
}

func (o *occurrenceOnSave) check(ctx context.Context, receipt seam.PalaceMemoryReceipt) occurrenceCheck {
	candidates, err := o.candidates(ctx, receipt)
	if err != nil {
		return occurrenceCheck{outcome: &seam.PalaceOccurrenceOutcome{Outcome: occurrenceUnavailable, Cause: occurrenceCause(err)}}
	}
	check := occurrenceCheck{candidates: len(candidates)}
	if len(candidates) == 0 {
		check.outcome = &seam.PalaceOccurrenceOutcome{Outcome: occurrenceNone}
		return check
	}
	top := candidates[0]
	check.topDense, check.topLexical = occurrenceEvidence(top)
	if occurrenceAgrees(top, receipt.Memory.MemoryType) {
		return o.link(ctx, receipt, top, check)
	}
	possible := make([]seam.PalaceOccurrenceCandidate, 0, occurrenceSuggestionLimit)
	for _, item := range candidates {
		if len(possible) == occurrenceSuggestionLimit {
			break
		}
		if occurrenceHasArm(item) {
			possible = append(possible, occurrenceCandidate(item))
		}
	}
	if len(possible) == 0 {
		check.outcome = &seam.PalaceOccurrenceOutcome{Outcome: occurrenceNone}
		return check
	}
	check.outcome = &seam.PalaceOccurrenceOutcome{Outcome: occurrenceSuggested, Possible: possible}
	return check
}

// link writes the occurrence_of edge. A link failure is reported, never
// returned: the save has already been persisted.
func (o *occurrenceOnSave) link(ctx context.Context, receipt seam.PalaceMemoryReceipt, top seam.PalaceRecallItem, check occurrenceCheck) occurrenceCheck {
	target := occurrenceCandidate(top)
	if next, ok := o.oneHop(ctx, receipt.Database, top.Memory.ID, receipt.Memory.ID); ok {
		target = seam.PalaceOccurrenceCandidate{MemoryID: next.ID, Subject: next.Subject}
	}
	strength := 1.0
	_, err := o.graph.MutateGraph(ctx, seam.PalaceGraphMutation{
		CommandID:    occurrenceCommandID(receipt.Database, receipt.Memory.ID, target.MemoryID),
		Database:     receipt.Database,
		Action:       seam.PalaceGraphLink,
		SourceID:     receipt.Memory.ID,
		TargetID:     target.MemoryID,
		RelationType: occurrenceRelation,
		Strength:     &strength,
	})
	if err != nil {
		check.outcome = &seam.PalaceOccurrenceOutcome{Outcome: occurrenceUnavailable, Cause: occurrenceCause(err)}
		return check
	}
	check.linkedTo = target.MemoryID
	check.outcome = &seam.PalaceOccurrenceOutcome{Outcome: occurrenceLinked, LinkedTo: &target}
	return check
}

// candidates recalls against the new memory's subject and the first 600 bytes
// of its body, then drops the new memory itself: a memory is never its own
// occurrence.
func (o *occurrenceOnSave) candidates(ctx context.Context, receipt seam.PalaceMemoryReceipt) ([]seam.PalaceRecallItem, error) {
	page, err := o.recall.RecallSingle(ctx, seam.PalaceRecallSingleRequest{
		Database: receipt.Database,
		RecallOptions: seam.RecallOptions{
			Query:   occurrenceQuery(receipt.Memory),
			Archive: seam.PalaceArchiveActive,
			Limit:   occurrenceRecallLimit,
		},
	})
	if err != nil {
		return nil, err
	}
	kept := make([]seam.PalaceRecallItem, 0, len(page.Results))
	for _, item := range page.Results {
		if item.Memory.ID != receipt.Memory.ID {
			kept = append(kept, item)
		}
	}
	return kept, nil
}

// oneHop returns the memory the agreeing candidate is itself an occurrence of,
// when it has an outgoing occurrence_of edge. A read failure is logged and the
// candidate stands in for its own ur-memory: the evidence still supports
// linking at the level it was observed.
func (o *occurrenceOnSave) oneHop(ctx context.Context, database string, candidateID, newID int64) (seam.PalaceGraphMemory, bool) {
	if o.graphRead == nil {
		return seam.PalaceGraphMemory{}, false
	}
	page, err := o.graphRead.QueryGraph(ctx, seam.PalaceGraphQuery{
		Database: database, MemoryID: candidateID, Direction: seam.PalaceGraphOutgoing, Limit: occurrenceGraphEdgeLimit,
	})
	if err != nil {
		slog.WarnContext(ctx, "palace occurrence anchor read failed", "module", "palace.toolface",
			"database", database, "memory_id", candidateID, "cause", occurrenceCause(err))
		return seam.PalaceGraphMemory{}, false
	}
	for _, edge := range page.Edges {
		if edge.RelationType != occurrenceRelation || edge.Target.Missing || edge.Target.ID < 1 ||
			edge.Target.ID == candidateID || edge.Target.ID == newID {
			continue
		}
		return edge.Target, true
	}
	return seam.PalaceGraphMemory{}, false
}

var _ seam.PalaceMemoryService = (*occurrenceOnSave)(nil)
