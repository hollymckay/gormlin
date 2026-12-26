package palace

// Provenance: ported from the earlier implementation (2026-09-21). Same
// header as recall_gate.go. Adaptation: fusedRelevanceCandidate builds
// FusedCandidate by ID instead of Memory pointer; assertions are unchanged.

import (
	"testing"
)

// A short exact query ('UC', "Thor's Hammer") hits one memory on the lexical
// arm while the vector arm prefers another. Both come back, in fused order;
// the old ambiguity rule returned nothing (gormlin_bugs:533, :620, :663).
func TestRelevanceGateKeepsBothArmsWhenTheyDisagree(t *testing.T) {
	dense := fusedRelevanceCandidate(21, 0.90, 0, 0)
	lexical := fusedRelevanceCandidate(22, 0, RelevanceBM25FFloor, 0)

	got := GateFusedCandidates([]FusedCandidate{lexical, dense})
	if len(got.Candidates) != 2 || got.Candidates[0].ID != 22 || got.Candidates[1].ID != 21 {
		t.Fatalf("accepted = %+v, want lexical 22 then dense 21", got.Candidates)
	}
	if got.Decisions[0].ReasonCode != RelevanceReasonPassedBM25FFloor ||
		got.Decisions[1].ReasonCode != RelevanceReasonPassedDenseFloor {
		t.Fatalf("decisions = %+v, want bm25f then dense floor passes", got.Decisions)
	}
	if got.ReasonCode == RelevanceReasonRejectedAmbiguous {
		t.Fatalf("gate still reports ambiguity: %+v", got)
	}
}

func fusedRelevanceCandidate(id int64, dense, bm25f, fusionScore float64) FusedCandidate {
	trace := &FusionTrace{}
	if dense != 0 {
		trace.Dense = &DenseCandidate{RawCosine: dense}
		trace.DenseRawCosine = dense
		trace.DenseRank = 1
	}
	if bm25f != 0 {
		trace.BM25F = &BM25FCandidate{Score: bm25f}
		trace.BM25FScore = bm25f
		trace.BM25FRank = 1
	}
	return FusedCandidate{ID: id, FusionScore: fusionScore, Trace: trace}
}
