package palace

// Provenance: ported from the earlier implementation (2026-09-21).
// Recall stage 4 (dense arm): dense scans only the caller's cohort, uses raw
// cosine that is never centered, clamped or rescaled, orders by descending
// cosine then ascending ID, and truncates to the arm bound; a zero-norm query
// yields no candidates and is counted in no exclusion bucket.
//
// Adaptation at the type seam:
// the Engine method and its e.mu.RLock become a free function over
// View.EachVector; DenseVectorSpace{Dims} becomes VectorCohort; the
// model-mismatch count becomes the out-of-cohort count from
// View.VectorCohorts, read by the caller rather than counted again here —
// EachVector only ever yields vectors already in the requested cohort, so
// this function has no missing/mismatch bucket left to report.
// EachVector yields the archived flag with the vector, so no
// Memory(id) lookup is needed for an archive gate; here archive and every
// other pool-predicate rule (stage 2) are already decided by pool
// membership, so a vector is kept only when its ID is in the caller's pool.

import (
	"context"
	"math"
	"sort"

	"github.com/jeffpierce/gormlin/internal/seam"
)

// DenseCandidate is one raw-cosine result from the dense candidate arm.
// RawCosine is never centered, clamped, rescaled, or normalized against the
// other candidates.
type DenseCandidate struct {
	ID        int64
	RawCosine float64
	Cohort    VectorCohort
	// Piece is the best-matching piece's byte range in the memory's content,
	// set only for a memory embedded as several pieces (embedding_pieces.go).
	// RawCosine is that piece's.
	Piece *seam.PalaceTextRange
}

// DenseCandidateReport contains the dense arm's ranked candidates. Missing
// and out-of-cohort accounting comes from the caller's own
// View.VectorCohorts read, never repeated
// here.
type DenseCandidateReport struct {
	Candidates []DenseCandidate
}

// DenseCandidates returns up to k pool members ranked by raw cosine
// similarity to query, scanning only the named cohort of view. It is
// candidate generation only: no scoring arm is merged and no access
// statistic is touched. Ties are deterministic by ascending memory ID.
//
// pool is the stage-2 candidate pool (already archive- and predicate-exact
// exclusion-filtered); a vector outside the pool never becomes a candidate,
// matching Stage 2's rule that an excluded document cannot consume a result
// slot in any arm.
func DenseCandidates(ctx context.Context, view View, cohort VectorCohort, pool map[int64]Memory, query []float32, k int) (DenseCandidateReport, error) {
	report := DenseCandidateReport{}
	if view == nil || len(pool) == 0 || k <= 0 {
		return report, nil
	}

	queryNorm := denseL2Norm(query)
	if queryNorm == 0 {
		return report, nil
	}
	if len(query) != cohort.Dimensions || math.IsNaN(queryNorm) || math.IsInf(queryNorm, 0) {
		return DenseCandidateReport{}, projectionRefused("The recall query vector is invalid for its cohort.", "recall_query_vector_invalid")
	}

	var scanFailure error
	pieces := map[int64]int{}
	split := map[int64]Memory{}
	err := view.EachVector(ctx, cohort, func(id int64, vector []float32, archived bool) bool {
		member, ok := pool[id]
		if !ok {
			return true
		}
		// A memory embedded as several pieces scores as its best piece. The
		// view yields piece 1 (Vector) of a memory whose pieces are all stored
		// (memoryVectorsComplete); the rest are read from the view's own record,
		// never from the pool's copy, which another generation may have made.
		var rest [][]float32
		if !embeddingFitsOnePiece(member.Subject, member.Content) {
			stored, found := view.Memory(id)
			if !found {
				return true
			}
			split[id], rest = stored, stored.PieceVectors
		}
		best, at := 0.0, 0
		for i := 0; i <= len(rest); i++ {
			v := vector
			if i > 0 {
				v = rest[i-1]
			}
			if len(v) != len(query) {
				scanFailure = projectionUnavailable("The recall vector view returned an invalid cohort vector.", "recall_cohort_vector_invalid")
				return false
			}
			score := denseCosine(query, v, queryNorm)
			if math.IsNaN(score) || math.IsInf(score, 0) {
				scanFailure = projectionUnavailable("The recall vector view returned an invalid cohort vector.", "recall_cohort_vector_invalid")
				return false
			}
			if i == 0 || score > best {
				best, at = score, i
			}
		}
		if len(rest) > 0 {
			pieces[id] = at
		}
		report.Candidates = append(report.Candidates, DenseCandidate{
			ID:        id,
			RawCosine: best,
			Cohort:    cohort,
		})
		return true
	})
	if err != nil {
		return DenseCandidateReport{}, err
	}
	if scanFailure != nil {
		return DenseCandidateReport{}, scanFailure
	}

	sort.Slice(report.Candidates, func(i, j int) bool {
		left, right := report.Candidates[i], report.Candidates[j]
		if left.RawCosine != right.RawCosine {
			return left.RawCosine > right.RawCosine
		}
		return left.ID < right.ID
	})
	if len(report.Candidates) > k {
		report.Candidates = report.Candidates[:k]
	}
	for i := range report.Candidates {
		if at, ok := pieces[report.Candidates[i].ID]; ok {
			report.Candidates[i].Piece = memoryPieceRange(split[report.Candidates[i].ID], at)
		}
	}
	return report, nil
}

// denseCosine computes dot(a, b) / (aNorm * norm(b)). aNorm is pre-computed
// for the query vector, matching the earlier cosineSimilarity signature.
func denseCosine(a, b []float32, aNorm float64) float64 {
	bNorm := denseL2Norm(b)
	if bNorm == 0 {
		return 0
	}
	var dot float64
	for i := range a {
		dot += float64(a[i]) * float64(b[i])
	}
	return dot / (aNorm * bNorm)
}

// denseL2Norm returns the Euclidean norm of a vector.
func denseL2Norm(v []float32) float64 {
	var sum float64
	for _, x := range v {
		value := float64(x)
		sum += value * value
	}
	return math.Sqrt(sum)
}
