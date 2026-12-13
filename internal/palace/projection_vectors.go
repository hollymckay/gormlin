package palace

// projection_vectors.go — the vector half of a projection View.
//
// Gormlin-native file, written by the Store owner with projection_view.go.
// EachVector yields the archived flag beside the vector,
// so a projection that hides archived rows filters in the scan. A cohort is
// always the caller's, never invented by the view, because configuration is
// not snapshot state.

import (
	"context"
	"sort"
)

// VectorCohorts explains the whole stored population by count. Every usable
// vector is reported under its own cohort; memories with no vector, or a vector
// this store would refuse to score (non-finite, zero-norm, out of bounds), are
// reported under the zero cohort, so an index-coverage projection can see the
// uncovered population without a vector ever leaving the view. Order is
// deterministic: the zero cohort first, then model, scheme, dimension.
func (v *storeView) VectorCohorts(ctx context.Context) ([]VectorCohortStat, error) {
	if !v.borrow() {
		return nil, v.releasedError()
	}
	stats := map[VectorCohort]*VectorCohortStat{}
	for _, id := range v.walk().ids {
		if err := memoryContext(ctx); err != nil {
			return nil, err
		}
		stored := v.snap.Memories[id]
		if stored == nil {
			continue
		}
		cohort := VectorCohort{}
		if memoryVectorsComplete(*stored) {
			cohort = storedVectorCohort(*stored)
		}
		stat := stats[cohort]
		if stat == nil {
			stat = &VectorCohortStat{Cohort: cohort}
			stats[cohort] = stat
		}
		stat.Memories++
		if stored.IsArchived {
			stat.Archived++
		}
	}
	out := make([]VectorCohortStat, 0, len(stats))
	for _, stat := range stats {
		out = append(out, *stat)
	}
	sort.Slice(out, func(i, j int) bool { return vectorCohortLess(out[i].Cohort, out[j].Cohort) })
	return out, nil
}

// EachVector yields ascending memory ID, the stored vector's backing array, and
// the archived flag. An incomplete cohort is refused rather than
// matched loosely: a partly-specified cohort would silently score vectors from
// a superseded model. A stored digest is not part of the match.
func (v *storeView) EachVector(ctx context.Context, cohort VectorCohort, fn func(id int64, vector []float32, archived bool) bool) error {
	if !v.borrow() {
		return v.releasedError()
	}
	if !cohortComplete(cohort) {
		return projectionRefused("The Palace vector cohort is incomplete.", "projection_cohort_invalid")
	}
	for _, id := range v.walk().ids {
		if err := memoryContext(ctx); err != nil {
			return err
		}
		stored := v.snap.Memories[id]
		if stored == nil || !memoryVectorsComplete(*stored) || !sameVectorCohort(storedVectorCohort(*stored), cohort) {
			continue
		}
		if !fn(stored.ID, stored.Vector, stored.IsArchived) {
			return nil
		}
	}
	return nil
}

// storedVectorCohort is a stored vector's cohort: the model that made it, its
// input scheme (kept in EmbedModelVersion) and its returned dimensions. A digest an old vector still carries
// is left out, so two vectors that differ only by digest are one cohort in every
// count, projection and comparison (jeff 2026-11-27 14:58).
//
// The model is canonical (canonicalEmbeddingModel): Ollama serves "m" and
// "m:latest" as one model, search treats them as one (sameEmbeddingModel), so
// every grouping that keys on this cohort does too.
func storedVectorCohort(memory Memory) VectorCohort {
	return VectorCohort{Model: canonicalEmbeddingModel(memory.EmbedModel), InputScheme: memory.EmbedModelVersion, Dimensions: len(memory.Vector)}
}

func vectorCohortLess(a, b VectorCohort) bool {
	if a.Model != b.Model {
		return a.Model < b.Model
	}
	if a.InputScheme != b.InputScheme {
		return a.InputScheme < b.InputScheme
	}
	return a.Dimensions < b.Dimensions
}
