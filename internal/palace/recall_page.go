package palace

// Provenance: ported from the earlier implementation (the RecallResult shaping,
// graphContextForSeeds and the global merge, 2026-09-21). Named split of
// recall.go at a function boundary for the 300-line bound: stage 9 and the
// bounded page shaping for both entry points.
//
// Adaptation at the type seam: RecallSingleResult/RecallManyResult and their
// *Memory-carrying items become seam.PalaceRecallPage and
// seam.PalaceRecallItem, so no Memory, vector or View crosses out of
// internal/palace — only the bounded summary palace_memory.go already defines.
// The earlier recallManySyntheticMemory copy is dropped: a candidate here carries
// an ID, not a *Memory, so a cross-database call only has to remap IDs.
//
// The cross-database global merge is the named split recall_page_many.go.

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/jeffpierce/gormlin/internal/seam"
)

func recallSummary(source ProjectionSource, memory Memory) seam.PalaceMemorySummary {
	return seam.PalaceMemorySummary{ID: memory.ID, Subject: memory.Subject, MemoryType: memory.MemoryType,
		UpdatedAt: memory.UpdatedAt.UTC().Format(time.RFC3339Nano), Archived: memory.IsArchived,
		Foundational: memory.Foundational, WrittenBy: writtenByFor(source, memoryWriter(memory))}
}

// recallEvidence copies the per-arm evidence a fused candidate carried. It is
// diagnostic detail only: nothing here participated in ordering, and no vector
// component is ever included.
func recallEvidence(trace *FusionTrace) *seam.PalaceRecallEvidence {
	if trace == nil {
		return nil
	}
	evidence := seam.PalaceRecallEvidence{AnchorKind: string(trace.AnchorKind)}
	if trace.BM25F != nil {
		evidence.BM25FScore = trace.BM25FScore
		evidence.BM25FMatchedFields = append([]string(nil), trace.BM25FMatchedFields...)
		evidence.BM25FMatchedTerms = trace.BM25F.Evidence.DistinctTerms()
	}
	if trace.Dense != nil {
		evidence.DenseRawCosine = trace.DenseRawCosine
		evidence.DenseCohort = trace.DenseCohort.Model
		evidence.DensePiece = trace.Dense.Piece
	}
	return &evidence
}

func recallReasonByID(decisions []RelevanceGateDecision) map[int64]string {
	reasons := make(map[int64]string, len(decisions))
	for _, decision := range decisions {
		reasons[decision.ID] = decision.ReasonCode
	}
	return reasons
}

// singlePage shapes the single-database page, then runs stage 9 when the caller
// asked for graph context.
func (s *RecallService) singlePage(ctx context.Context, view View, normalized recallNormalized,
	local recallLocal, profile seam.PalaceEmbeddingProfile) (seam.PalaceRecallPage, error) {
	gen := view.Generation()
	page := seam.PalaceRecallPage{
		Scope:                  seam.PalaceRecallScopeSingle,
		ScopeWarning:           RecallScopeWarningSingle,
		SearchMethod:           local.searchMethod,
		GateReasonCode:         seam.PalaceRecallGate(local.gate.ReasonCode),
		AuthorityIntent:        string(local.intent),
		AuthorityIntentWarning: normalized.IntentWarning,
		Profile:                profile,
		Generations: []seam.PalaceRecallGeneration{{Database: local.database,
			Sequence: gen.Sequence, Digest: gen.Digest}},
		ObservedAt: time.Now().UTC().Format(time.RFC3339Nano),
		Coverage:   []seam.PalaceRecallCoverage{local.coverage},
	}
	if local.degradation != nil {
		page.Degradation = &seam.PalaceRecallDegradation{Mode: local.degradation.Mode,
			Arms: append([]string(nil), local.degradation.Arms...)}
	}
	reasons := recallReasonByID(local.gate.Decisions)
	bundles := local.authorityOut.Bundles
	page.Results = make([]seam.PalaceRecallItem, 0, len(local.accepted)+len(local.expanded))
	for _, candidate := range local.accepted {
		memory, ok := local.pool[candidate.ID]
		if !ok {
			continue
		}
		item := seam.PalaceRecallItem{Memory: recallSummary(s.source, memory), Database: local.database,
			Score: candidate.FusionScore, Rank: candidate.Rank, Scope: seam.PalaceRecallScopeSingle,
			ScopeWarning: RecallScopeWarningSingle, GateReasonCode: seam.PalaceRecallGate(reasons[candidate.ID]),
			Evidence: recallEvidence(candidate.Trace)}
		if raw, present := bundles[candidate.ID]; present && len(raw) > 0 {
			item.AuthorityBundle = json.RawMessage(raw)
		}
		page.Results = append(page.Results, item)
	}
	var err error
	page.GraphContext, err = s.graphContext(ctx, view, normalized, page.Results)
	if err != nil {
		return seam.PalaceRecallPage{}, err
	}
	page.Results = append(page.Results, s.expandedItems(local, reasons)...)
	page.GraphBundles, err = recallGraphBundles(local)
	if err != nil {
		return seam.PalaceRecallPage{}, err
	}
	page.Count = len(page.Results)
	return page, ctx.Err()
}

// expandedItems appends stage 8's additive neighbours. They are appended after
// the flat-plus-authority prefix and never reorder it; each carries its own
// walk provenance in the seam's opaque GraphExpansion slot.
func (s *RecallService) expandedItems(local recallLocal, reasons map[int64]string) []seam.PalaceRecallItem {
	if len(local.expanded) == 0 {
		return nil
	}
	items := make([]seam.PalaceRecallItem, 0, len(local.expanded))
	rank, dropped := 0, 0
	for _, candidate := range local.accepted {
		if candidate.Rank > rank {
			rank = candidate.Rank
		}
	}
	for _, expanded := range local.expanded {
		memory, ok := local.pool[expanded.ID]
		if !ok {
			continue
		}
		rank++
		item := seam.PalaceRecallItem{Memory: recallSummary(s.source, memory), Database: local.database,
			Score: expanded.Score, Rank: rank, Scope: seam.PalaceRecallScopeSingle,
			ScopeWarning: RecallScopeWarningSingle, GateReasonCode: seam.PalaceRecallGate(reasons[expanded.ID]),
			Evidence: recallEvidence(expanded.Trace)}
		detail := map[string]any{"origin": string(expanded.Origin), "distance": expanded.Distance,
			"distance_penalty": expanded.DistancePenalty, "query_score": expanded.QueryScore,
			"receipts": expanded.Receipts}
		if raw, err := json.Marshal(detail); err == nil {
			item.GraphExpansion = json.RawMessage(raw)
		} else {
			// One DEBUG line per neighbour; the page's one WARN below counts them.
			s.log.Debug("palace recall graph receipt encoding failed", "module", string(seam.ModulePalaceRecall),
				"database", local.database, "memory_id", expanded.ID, "cause", "invalid_path_receipt")
			dropped++
			continue
		}
		items = append(items, item)
	}
	if dropped > 0 {
		s.log.Warn("palace recall graph receipt encoding failed", "module", string(seam.ModulePalaceRecall),
			"database", local.database, "neighbours", dropped, "cause", "invalid_path_receipt",
			"effect", "those graph neighbours are left off the page")
	}
	return items
}

// graphContext is stage 9: the neighbourhood from the top GraphTopN
// post-authority results, default 5, at depth 1 in mode summary, capped by
// the crosslink contract's own node cap inside BuildGraphContext. An error
// is returned rather than silently dropping the requested stage.
func (s *RecallService) graphContext(ctx context.Context, view View, normalized recallNormalized,
	results []seam.PalaceRecallItem) (json.RawMessage, error) {
	if !normalized.Opts.GraphContext || len(results) == 0 {
		return nil, nil
	}
	topN := normalized.Opts.GraphTopN
	if topN <= 0 {
		topN = 5
	}
	if topN > len(results) {
		topN = len(results)
	}
	seeds := make([]int64, 0, topN)
	for _, item := range results[:topN] {
		seeds = append(seeds, item.Memory.ID)
	}
	// archive=active: an archived memory is never a node, never an edge end and
	// never spends the cap (Jeff 12:53 PT, "The search itself should ignore
	// memories with an archived flag").
	activeOnly := normalized.Filter.Archive == seam.PalaceRecallArchiveActive
	built, err := BuildGraphContextScoped(ctx, view, seeds, 1, "summary", similarityDerivedFor(ctx, s.source, view), activeOnly)
	if err != nil {
		return nil, err
	}
	if built == nil {
		return nil, errors.New("palace: requested recall graph context unavailable")
	}
	gen := view.Generation()
	shaped := seam.PalaceGraphContextReply{Database: view.Database(),
		Generation: seam.PalaceGraphGeneration{Database: view.Database(), Sequence: gen.Sequence, Digest: gen.Digest, GraphRevision: gen.GraphRevision},
		Mode:       "summary", Depth: 1, SeedIDs: seeds, NodeCap: GraphContextNodeCap(len(seeds)),
		Nodes: graphContextNodesWire(view.Database(), built.Nodes, built.Archived), Edges: graphContextEdgesWire(built.Edges),
		TotalEdges: built.TotalEdges, Truncated: built.Truncated, OmittedNodes: built.OmittedNodes,
		ObservedAt:      time.Now().UTC().Format(time.RFC3339Nano),
		EdgeClassCounts: built.ClassCounts, SimilarityState: built.SimilarityState,
		SimilarityPendingSeeds: built.PendingSeeds, SkippedArchived: built.SkippedArchived}
	raw, err := json.Marshal(shaped)
	return raw, err
}
