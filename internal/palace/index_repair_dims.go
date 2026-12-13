package palace

// index_repair_dims.go — how an index run learns what the configured model
// returns now, and what that changes about the run.
//
// Nothing asks the embedder for a model's dimensions (no /api/tags, no
// /api/show, no probe request; jeff 2026-11-27 14:58). A run starts with
// dimensions 0, meaning "not yet known", and its first real embedding fills
// them in. From then on:
//
//   - a later embedding of a different size fails that item with
//     embedding_dimensions_changed instead of being stored as a success
//     (embedding_http.go), and
//   - a repair run adds the configured model's stored vectors whose size
//     differs from the learned one: they are invisible to the search gate
//     (embeddingCompatible), so repair is the only thing that brings them back.

import (
	"fmt"
	"sort"

	"github.com/jeffpierce/gormlin/internal/seam"
)

// embeddingDimensionsChanged is the typed cause of an embedding whose size is
// not the size this run already recorded for the configured model.
func embeddingDimensionsChanged(want, got int) error {
	return memoryError(seam.CodeProviderRejected, seam.PhaseProvider, seam.RetryCauseDependent,
		fmt.Sprintf("The embedding has %d dimensions; this index run's earlier embeddings had %d. Nothing was saved for this memory.", got, want),
		"embedding_dimensions_changed")
}

// sameModelVector reports a stored, valid vector made by the configured model
// under the current input scheme: the vectors whose dimensions are the open
// question for a repair run.
func sameModelVector(memory Memory, profile seam.PalaceEmbeddingProfile) bool {
	return memoryVectorsComplete(memory) && sameEmbeddingModel(memory.EmbedModel, profile.Model) &&
		memory.EmbedModelVersion == profile.InputScheme
}

// addRepairDimensionProbe gives a repair run with no other target one target to
// learn the model's dimensions from, but only when the configured model's
// stored vectors in scope already disagree on their size: then at least one
// group is a repair target, and only a real embedding can say which. A scope
// whose vectors all share one size costs no embedding.
func addRepairDimensionProbe(run *indexRun, engine *snapshotData, profile seam.PalaceEmbeddingProfile) {
	if run.Mode != "repair" || len(run.Targets) != 0 || engine == nil {
		return
	}
	if probe := repairProbeCandidate(*run, engine.Memories, profile); probe != nil {
		run.Targets[probe.ID] = indexTarget{MemoryID: probe.ID, UpdatedAt: probe.UpdatedAt.UTC().Format(timeRFC3339Nano)}
		recomputeIndexCounts(run)
	}
}

// repairProbeCandidate is the lowest-ID in-scope vector of the configured model
// that the run does not target yet, or nil when the model's vectors in scope
// all share one size (the no-embedding ruling above) or none is left.
func repairProbeCandidate(run indexRun, memories map[int64]*Memory, profile seam.PalaceEmbeddingProfile) *Memory {
	sizes := map[int]bool{}
	var probe *Memory
	for id, memory := range memories {
		if memory == nil || !archiveIndexMatch(*memory, run.Archive) || !sameModelVector(*memory, profile) {
			continue
		}
		sizes[len(memory.Vector)] = true
		if _, targeted := run.Targets[id]; !targeted && (probe == nil || memory.ID < probe.ID) {
			probe = memory
		}
	}
	if len(sizes) < 2 {
		return nil
	}
	return probe
}

// addNextRepairProbe runs when a repair run's queue is empty and the run still
// does not know the model's dimensions: whatever happened to the rows it tried
// (refused, deleted, changed), the next candidate becomes a target so a later row
// can teach the run its size. Probing only on an empty queue means a probe never
// waits behind a row that might teach the size first. Each call adds at most one
// probe and a candidate is never added twice, so this ends. It returns the
// added ID, or 0 without saving anything.
func (s *IndexService) addNextRepairProbe(database, runID string) (int64, error) {
	s.store.mu.Lock()
	engine, err := s.store.readExistingEngineLocked(database)
	var probe *Memory
	if err == nil {
		if run, ok := engine.IndexRuns[runID]; ok && run.Mode == "repair" && run.Profile.Dimensions == 0 {
			probe = repairProbeCandidate(run, engine.Memories, run.Profile)
		}
	}
	s.store.mu.Unlock()
	if err != nil || probe == nil {
		return 0, err
	}
	var added int64
	_, err = s.persistRunIn(database, runID, func(run *indexRun, memories map[int64]*Memory) {
		if run.Mode != "repair" || run.Profile.Dimensions != 0 {
			return
		}
		if next := repairProbeCandidate(*run, memories, run.Profile); next != nil {
			added = next.ID
			run.Targets[next.ID] = indexTarget{MemoryID: next.ID, UpdatedAt: next.UpdatedAt.UTC().Format(timeRFC3339Nano)}
			run.UpdatedAt = indexNow()
			recomputeIndexCounts(run)
		}
	})
	return added, err
}

// skipUnneededRepairTarget reports that a repair target no longer needs an
// embedding: once the run knows the model's size, a row whose stored vector is
// the configured model's, usable and of that size is not a repair target (it was
// a probe, or something else embedded it meanwhile). A pending one leaves the
// run; a failed one keeps its failure and is not tried again. The row is read
// under the same Store lock that removes the target, so a text edit that clears
// its vector cannot land between the check and the removal.
func (s *IndexService) skipUnneededRepairTarget(run indexRun, target indexTarget) (bool, error) {
	if run.Mode != "repair" || run.Profile.Dimensions < 1 || target.State == "succeeded" {
		return false, nil
	}
	skip := false
	_, err := s.persistRunIf(run.Database, run.RunID, func(current *indexRun, memories map[int64]*Memory) bool {
		now, targeted := current.Targets[target.MemoryID]
		memory := memories[target.MemoryID]
		if !targeted || now.State == "succeeded" || memory == nil || current.Profile.Dimensions < 1 ||
			!sameModelVector(*memory, current.Profile) || len(memory.Vector) != current.Profile.Dimensions {
			return false
		}
		skip = true
		if now.State != "" {
			return false // a failed target keeps its failure; nothing to save
		}
		delete(current.Targets, target.MemoryID)
		delete(current.Issues, target.MemoryID)
		current.UpdatedAt = indexNow()
		recomputeIndexCounts(current)
		return true
	})
	if err != nil {
		return false, err
	}
	return skip, nil
}

// learnRunProfile records the profile of the run's first real embedding and,
// for a repair run, adds every in-scope vector from the configured model whose
// size differs from it, in the same save: a run interrupted after learning
// never loses the targets that learning implied. It returns, ascending, every
// such target still pending, including any the embedding's own commit already
// added (learnFirstProfileInCommit), for the worker's queue.
func (s *IndexService) learnRunProfile(database, runID string, profile seam.PalaceEmbeddingProfile) (indexRun, []int64, error) {
	var pending []int64
	run, err := s.persistRunIn(database, runID, func(run *indexRun, memories map[int64]*Memory) {
		run.Profile, run.UpdatedAt = profile, indexNow()
		pending = addRepairSizeTargets(run, memories)
		recomputeIndexCounts(run)
	})
	if err != nil {
		return run, nil, err
	}
	return run, pending, nil
}

// addRepairSizeTargets adds, to a repair run that knows its size, every in-scope
// vector of the configured model whose size differs, and returns the IDs of all
// such targets that are still pending, ascending.
func addRepairSizeTargets(run *indexRun, memories map[int64]*Memory) []int64 {
	if run.Mode != "repair" || run.Profile.Dimensions < 1 {
		return nil
	}
	var pending []int64
	for id, memory := range memories {
		if memory == nil || !archiveIndexMatch(*memory, run.Archive) || !sameModelVector(*memory, run.Profile) ||
			len(memory.Vector) == run.Profile.Dimensions {
			continue
		}
		target, targeted := run.Targets[id]
		if !targeted {
			target = indexTarget{MemoryID: id, UpdatedAt: memory.UpdatedAt.UTC().Format(timeRFC3339Nano)}
			run.Targets[id] = target
		}
		if target.State == "" {
			pending = append(pending, id)
		}
	}
	sort.Slice(pending, func(i, j int) bool { return pending[i] < pending[j] })
	return pending
}
