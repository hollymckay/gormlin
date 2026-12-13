package palace

// index_coverage_compute.go — the ONE rebuild pass behind the index-coverage
// projection: two walks over one View producing every count it publishes.
//
// Gormlin-native; nothing ported into it.
//
// Named split of internal/palace/index_coverage.go at the compute boundary, for
// the 300-line file limit. index_coverage.go keeps the projection's state, its
// Projection methods and Read; this file is the counting.
//
// The two passes are not interchangeable and the split makes that visible:
//
//   - EachVector over the PINNED COHORT counts `embedded` and, with the archived
//     flag that pass carries, `embedded_archived`. It is the only place
//     that knows "in the pinned cohort" and "archived" at once, which is why a
//     cohort-scoped archived count has to be taken here or not at all.
//   - EachMemory over the WHOLE VIEW counts memories, archived, foundational,
//     missing, legacy_unrecorded, non_finite and the other cohorts' populations.
//
// A row already counted by the pinned pass is skipped by the second, so the two
// never double-count one memory.

import (
	"context"
	"sort"
	"strings"
)

// computeIndexCoverage is the one rebuild pass. cohort with an incomplete
// field is treated as "no pinned cohort configured yet": every valid vector
// then falls to legacy_unrecorded or an other cohort, never silently to
// embedded, because an incomplete cohort could never legitimately match one.
func computeIndexCoverage(ctx context.Context, view View, cohort VectorCohort) (indexCoverageCounts, []int64, []int64, error) {
	return computeIndexCoverageWithinBudget(ctx, view, cohort, ProjectionMaxEntries, ProjectionMaxRetainedBytes)
}

// computeIndexCoverageWithinBudget bounds the in-flight allocation against the
// space remaining after the caller accounts for any previously published state.
func computeIndexCoverageWithinBudget(ctx context.Context, view View, cohort VectorCohort, availableEntries int, availableBytes int64) (indexCoverageCounts, []int64, []int64, error) {
	if err := ctx.Err(); err != nil {
		return indexCoverageCounts{}, nil, nil, err
	}
	gen := view.Generation()
	metadataBytes := int64(len(gen.Database)) + int64(len(gen.Digest)) + indexCoverageCohortStringBytes(cohort)
	if !indexCoverageBuildWithinBounds(0, 0, 0, metadataBytes, availableEntries, availableBytes) {
		if err := ctx.Err(); err != nil {
			return indexCoverageCounts{}, nil, nil, err
		}
		return indexCoverageCounts{}, nil, nil, indexCoverageBoundFailure()
	}
	pinned := cohortComplete(cohort)
	var counts indexCoverageCounts
	if pinned {
		// The archived flag is taken HERE, in the pinned pass, rather than by a
		// Memory lookup per candidate — the whole point. It is the one place
		// in this projection that knows both "this vector is in the pinned cohort"
		// and "this memory is archived" at once, which is why cohort-scoped archived
		// coverage has to be counted here or not at all.
		if err := view.EachVector(ctx, cohort, func(_ int64, _ []float32, archived bool) bool {
			counts.Embedded++
			if archived {
				counts.EmbeddedArchived++
			}
			return true
		}); err != nil {
			return indexCoverageCounts{}, nil, nil, err
		}
	}

	otherCohorts := map[VectorCohort]*VectorCohortStat{}
	var missingSample, legacySample []int64
	cohortBytes := metadataBytes
	var buildErr error
	addSample := func(sample *[]int64, id int64) bool {
		if len(*sample) >= indexCoverageSampleCap {
			return true
		}
		allocated := cap(missingSample) + cap(legacySample)
		if *sample == nil {
			allocated += indexCoverageSampleCap
		}
		if !indexCoverageBuildWithinBounds(len(otherCohorts), len(missingSample)+len(legacySample)+1, allocated, cohortBytes, availableEntries, availableBytes) {
			buildErr = indexCoverageBoundFailure()
			return false
		}
		if *sample == nil {
			*sample = make([]int64, 0, indexCoverageSampleCap)
		}
		*sample = append(*sample, id)
		return true
	}
	err := view.EachMemory(ctx, func(memory Memory) bool {
		counts.Memories++
		if memory.IsArchived {
			counts.Archived++
		}
		if memory.Foundational {
			counts.Foundational++
		}
		switch {
		case memoryVectorMissing(memory):
			counts.Missing++
			return addSample(&missingSample, memory.ID)
		case !memoryVectorsComplete(memory):
			counts.NonFinite++
		default:
			mc := storedVectorCohort(memory)
			if pinned && sameVectorCohort(mc, cohort) {
				return true // already counted by the EachVector pass above
			}
			if mc.Model == "" || mc.InputScheme == "" {
				counts.LegacyUnrecorded++
				return addSample(&legacySample, memory.ID)
			}
			stat := otherCohorts[mc]
			if stat == nil {
				nextBytes := cohortBytes + indexCoverageCohortStringBytes(mc)
				if !indexCoverageBuildWithinBounds(len(otherCohorts)+1, len(missingSample)+len(legacySample), cap(missingSample)+cap(legacySample), nextBytes, availableEntries, availableBytes) {
					buildErr = indexCoverageBoundFailure()
					return false
				}
				// A projection must own the strings it retains after the View is released.
				mc.Model, mc.InputScheme = strings.Clone(mc.Model), strings.Clone(mc.InputScheme)
				cohortBytes = nextBytes
				stat = &VectorCohortStat{Cohort: mc}
				otherCohorts[mc] = stat
			}
			stat.Memories++
			if memory.IsArchived {
				stat.Archived++
			}
		}
		return true
	})
	if err != nil {
		return indexCoverageCounts{}, nil, nil, err
	}
	if err := ctx.Err(); err != nil {
		return indexCoverageCounts{}, nil, nil, err
	}
	if buildErr != nil {
		return indexCoverageCounts{}, nil, nil, buildErr
	}
	out := make([]VectorCohortStat, 0, len(otherCohorts))
	for _, stat := range otherCohorts {
		out = append(out, *stat)
	}
	sort.Slice(out, func(i, j int) bool { return vectorCohortLess(out[i].Cohort, out[j].Cohort) })
	counts.OtherCohorts = out
	return counts, missingSample, legacySample, nil
}
