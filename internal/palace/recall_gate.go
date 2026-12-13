package palace

// Provenance: ported from the earlier implementation (2026-09-21).
// Recall stage 6 (relevance gate): its two floors are contract constants in
// v1 — dense 0.60 and BM25F 1.0 — not configuration and not a leaf's knob.
// Per candidate, in order: an exact-anchor hit accepts as
// passed_exact_anchor; otherwise a present dense cosine at or above 0.60
// accepts as passed_dense_floor; otherwise a present BM25F score at or above
// 1.0 accepts as passed_bm25f_floor; otherwise the candidate is rejected as
// rejected_all_arms_weak. NaN and infinity never clear a floor.
//
// There is no ambiguity rule any more (Jeff, 2026-12-13: make memory useful).
// It threw away every accepted candidate whenever the dense and lexical
// floors picked disjoint memories, so an exact keyword hit on a short query
// ('UC', "Thor's Hammer", a person's name) came back empty because the
// vector arm liked something else. Both arms' accepted candidates are kept,
// in fused order, and the caller sees which arm admitted each one.
//
// Adaptation at the type seam: none beyond candidate identity — the gate
// reads only FusedCandidate.Trace's raw per-arm evidence, which already
// carries no Memory reference after recall_fusion.go's adaptation, so
// relevanceCandidateID drops its Memory-pointer fallback and returns
// candidate.ID directly.

import (
	"math"

	"github.com/jeffpierce/gormlin/internal/seam"
)

const (
	// RelevanceDenseFloor is a contract constant in v1: moving it
	// is a later amendment through the configuration authority, never an
	// edit inside this stage.
	RelevanceDenseFloor = 0.60
	// RelevanceBM25FFloor is a contract constant in v1.
	RelevanceBM25FFloor = 1.0
)

// Relevance gate reason codes are stable machine-readable explanations for
// both accepted and rejected candidates.
//
// The six values ARE internal/seam/palace_recall_arms.go's PalaceRecallGate*
// strings, referenced rather than respelled. This stage is their PRODUCER — that
// file's own header says so ("internal/palace/recall_gate.go's RelevanceReason*
// constants are the producing stage's own names for these same six values; that
// file is the gate's owner") — and the seam side exists because three packages
// that may not import each other read the same published decision. Referencing
// keeps the producer's names while leaving one declaration of the bytes.
const (
	RelevanceReasonPassedDenseFloor  = string(seam.PalaceRecallGatePassedDenseFloor)
	RelevanceReasonPassedBM25FFloor  = string(seam.PalaceRecallGatePassedBM25FFloor)
	RelevanceReasonPassedExactAnchor = string(seam.PalaceRecallGatePassedExactAnchor)

	RelevanceReasonRejectedEmpty       = string(seam.PalaceRecallGateRejectedEmpty)
	RelevanceReasonRejectedAllArmsWeak = string(seam.PalaceRecallGateRejectedAllArmsWeak)
	RelevanceReasonRejectedAmbiguous   = string(seam.PalaceRecallGateRejectedAmbiguous)
)

// RelevanceGateDecision records the decision for one fused candidate. ID is
// copied from the candidate so callers can log the decision without retaining
// a second pointer to the candidate.
type RelevanceGateDecision struct {
	ID         int64
	Accepted   bool
	ReasonCode string
}

// RelevanceGateResult is the first-class result of applying the relevance
// gate. An empty Candidates slice with a rejection reason is a successful,
// non-error no-answer outcome.
type RelevanceGateResult struct {
	Candidates []FusedCandidate
	Decisions  []RelevanceGateDecision
	ReasonCode string
}

// DecideRelevance evaluates one candidate using only the raw evidence carried
// by FusionTrace. FusionScore is deliberately not consulted: it is rank
// arithmetic and has no calibrated relevance meaning.
func DecideRelevance(candidate FusedCandidate) RelevanceGateDecision {
	decision := RelevanceGateDecision{
		ID:         relevanceCandidateID(candidate),
		ReasonCode: string(RelevanceReasonRejectedAllArmsWeak),
	}

	trace := candidate.Trace
	if trace == nil {
		return decision
	}

	if trace.Anchor != nil || trace.AnchorRank > 0 || trace.AnchorKind != "" {
		decision.Accepted = true
		decision.ReasonCode = string(RelevanceReasonPassedExactAnchor)
		return decision
	}

	if dense, present := relevanceDenseRawCosine(trace); present &&
		relevanceAtLeast(dense, RelevanceDenseFloor) {
		decision.Accepted = true
		decision.ReasonCode = string(RelevanceReasonPassedDenseFloor)
		return decision
	}

	if lexical, present := relevanceBM25FScore(trace); present &&
		relevanceAtLeast(lexical, RelevanceBM25FFloor) {
		decision.Accepted = true
		decision.ReasonCode = string(RelevanceReasonPassedBM25FFloor)
		return decision
	}

	return decision
}

// GateFusedCandidates filters a fused list using carried raw evidence. The
// input order is preserved among accepted candidates, and the input is not
// modified. Candidates admitted by different arms are all kept.
func GateFusedCandidates(candidates []FusedCandidate) RelevanceGateResult {
	if len(candidates) == 0 {
		return RelevanceGateResult{ReasonCode: string(RelevanceReasonRejectedEmpty)}
	}

	decisions := make([]RelevanceGateDecision, len(candidates))
	for i, candidate := range candidates {
		decisions[i] = DecideRelevance(candidate)
	}

	accepted := make([]FusedCandidate, 0, len(candidates))
	reason := RelevanceReasonRejectedAllArmsWeak
	for i, decision := range decisions {
		if !decision.Accepted {
			continue
		}
		accepted = append(accepted, candidates[i])
		if reason == RelevanceReasonRejectedAllArmsWeak ||
			decision.ReasonCode == RelevanceReasonPassedExactAnchor {
			reason = string(seam.PalaceRecallGate(decision.ReasonCode))
		}
	}
	if len(accepted) == 0 {
		accepted = nil
	}
	return RelevanceGateResult{
		Candidates: accepted,
		Decisions:  decisions,
		ReasonCode: string(reason),
	}
}

func relevanceCandidateID(candidate FusedCandidate) int64 {
	return candidate.ID
}

func relevanceDenseRawCosine(trace *FusionTrace) (float64, bool) {
	if trace == nil {
		return 0, false
	}
	present := trace.Dense != nil || trace.DenseRank > 0 || trace.DenseRawCosine != 0
	if !present {
		return 0, false
	}
	score := trace.DenseRawCosine
	if score == 0 && trace.Dense != nil {
		score = trace.Dense.RawCosine
	}
	return score, true
}

func relevanceBM25FScore(trace *FusionTrace) (float64, bool) {
	if trace == nil {
		return 0, false
	}
	present := trace.BM25F != nil || trace.BM25FRank > 0 || trace.BM25FScore != 0
	if !present {
		return 0, false
	}
	score := trace.BM25FScore
	if score == 0 && trace.BM25F != nil {
		score = trace.BM25F.Score
	}
	return score, true
}

func relevanceAtLeast(value, floor float64) bool {
	return !math.IsNaN(value) && !math.IsInf(value, 0) && value >= floor
}
