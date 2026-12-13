package palace

// index_worker_batch.go — the index worker's batched pass (index_batch_commit.go).
// A run that already knows its model's size takes its pending targets a batch
// at a time, whatever its mode. Only a run's first embedding keeps the
// per-record path in index_worker.go: it learns the profile and, for a repair
// run, adds the size targets that learning implies (index_repair_dims.go).
// Once the size is known, a repair batch drops the targets that no longer need
// an embedding (repairTargetUnneeded) before anything is sent.

import (
	"context"
	"errors"

	"github.com/jeffpierce/gormlin/internal/diag"
	"github.com/jeffpierce/gormlin/internal/seam"
)

// indexBatchReady reports that run takes the batched path: its first
// embedding has recorded the model's size.
func indexBatchReady(run indexRun) bool {
	return run.Profile.Dimensions > 0
}

// repairTargetUnneeded is skipUnneededRepairTarget's test (index_repair_dims.go)
// for a pending target: a repair run that knows its size does not embed a row
// whose stored vector is already the configured model's, usable and of that
// size (a probe, or a row something else embedded meanwhile).
func repairTargetUnneeded(run indexRun, memory *Memory) bool {
	return run.Mode == "repair" && run.Profile.Dimensions > 0 && memory != nil &&
		sameModelVector(*memory, run.Profile) && len(memory.Vector) == run.Profile.Dimensions
}

// dropUnneededRepairTargets removes, in one save, the pending targets of ids
// that repairTargetUnneeded still holds for under the save's own lock; a
// target that changed meanwhile stays and is settled as usual.
func (s *IndexService) dropUnneededRepairTargets(database, runID string, ids []int64) error {
	_, err := s.persistRunIf(database, runID, func(run *indexRun, memories map[int64]*Memory) bool {
		dropped := false
		for _, id := range ids {
			if target, ok := run.Targets[id]; ok && target.State == "" && repairTargetUnneeded(*run, memories[id]) {
				delete(run.Targets, id)
				delete(run.Issues, id)
				dropped = true
			}
		}
		if dropped {
			run.UpdatedAt = indexNow()
			recomputeIndexCounts(run)
		}
		return dropped
	})
	return err
}

// pendingIndexBatch reads, under the Store lock and without copying the run's
// targets, the run and up to indexBatchInputs pending targets from the head
// of queue. used is how many queue entries were consumed (settled ones are
// dropped, as the per-record path drops them). unneeded are the repair
// targets repairTargetUnneeded holds for; they are not in items. The returned
// run shares its maps with the published engine, which is never written: read
// only.
func (s *IndexService) pendingIndexBatch(database, runID string, queue []int64) (indexRun, []indexBatchItem, []int64, int, error) {
	s.store.mu.Lock()
	defer s.store.mu.Unlock()
	engine, err := s.store.readExistingEngineLocked(database)
	if err != nil {
		return indexRun{}, nil, nil, 0, err
	}
	run, ok := engine.IndexRuns[runID]
	if !ok {
		return indexRun{}, nil, nil, 0, errors.New("index run unavailable")
	}
	var items []indexBatchItem
	var unneeded []int64
	used := 0
	for _, id := range queue {
		if len(items) == indexBatchInputs {
			break
		}
		used++
		target, ok := run.Targets[id]
		if !ok || target.State != "" {
			continue
		}
		if repairTargetUnneeded(run, engine.Memories[id]) {
			unneeded = append(unneeded, id)
			continue
		}
		items = append(items, indexBatchItem{id: id, revision: target.UpdatedAt, command: targetCommandID(runID, id, target.UpdatedAt)})
	}
	return run, items, unneeded, used, nil
}

// indexBatchState is what a worker attempt carries between records.
type indexBatchState struct {
	unit        *diag.Unit
	settle      func() error
	committed   bool
	recordCause seam.Cause
	// inflight is the next wave, already sent while the previous one
	// committed; nil when none is.
	inflight *indexWave
}

// abandon cancels the wave in flight, if any, and waits for its requests to
// end. Its vectors are not committed; the requests already answered are
// billed. Called on every halt, so no request outlives its worker.
func (st *indexBatchState) abandon() {
	if st.inflight != nil {
		st.inflight.cancel()
		st.inflight.wait()
		st.inflight = nil
	}
}

// runIndexBatch embeds and commits one wave from the head of queue (one batch
// for local Ollama, up to indexRemoteRequests batches for a hosted embedder)
// and returns the queue left. halt reports that the attempt has ended (settled or
// failed) and the worker must return.
func (s *IndexService) runIndexBatch(ctx context.Context, st *indexBatchState, database, runID string, queue []int64) ([]int64, bool) {
	if ctx.Err() != nil {
		st.abandon()
		st.settle()
		return queue, true
	}
	// The wave launched by the previous call is already in flight; otherwise
	// read and launch one now.
	current := st.inflight
	st.inflight = nil
	if current == nil {
		var halt bool
		if current, queue, halt = s.readIndexWave(ctx, st, database, runID, queue); halt || current == nil {
			return queue, halt
		}
	}
	current.wait()
	// The next wave is read and sent before this one commits, so its requests
	// are in flight during the commit (on vgc the commit held the Store lock
	// 456 ms per wave, median, with nothing in flight).
	if len(queue) > 0 && ctx.Err() == nil {
		var halt bool
		if st.inflight, queue, halt = s.readIndexWave(ctx, st, database, runID, queue); halt {
			current.release()
			return queue, true
		}
	}
	queue, halt := s.finishIndexWave(ctx, st, database, runID, current, queue)
	if halt {
		st.abandon()
	}
	return queue, halt
}

// readIndexWave reads a wave from the head of queue (one batch for local
// Ollama, up to indexRemoteRequests batches for a hosted embedder), records
// its first record as the run's current one and starts embedding it. It
// returns nil when every entry it consumed needed no embedding.
func (s *IndexService) readIndexWave(ctx context.Context, st *indexBatchState, database, runID string, queue []int64) (*indexWave, []int64, bool) {
	unit := st.unit
	waveSize := 1
	if s.store.embeddingIsRemote(ctx) {
		waveSize = indexRemoteRequests
	}
	var run indexRun
	var groups []indexBatchGroup
	inputs := 0
	for len(groups) < waveSize && inputs < waveSize*indexBatchInputs && len(queue) > 0 {
		current, items, unneeded, used, err := s.pendingIndexBatch(database, runID, queue)
		if err != nil {
			s.markRuntimeFailure(database, runID, "The index run could not be read by its owner.")
			indexRunFailed(unit, "read_failed", seam.PhaseReconciliation, "run_unavailable", err)
			return nil, queue, true
		}
		run = current
		queue = queue[used:]
		if len(unneeded) > 0 {
			if err := s.dropUnneededRepairTargets(database, runID, unneeded); err != nil {
				s.markRuntimeFailure(database, runID, "The index run halted because progress could not be persisted.")
				unit.Set("memory_id", unneeded[0])
				indexRunFailed(unit, "skip_persist_failed", seam.PhaseCommit, "snapshot_save_failed", err)
				return nil, queue, true
			}
			st.committed = true
		}
		if len(items) == 0 {
			continue
		}
		ready, batch, early, read, err := s.readIndexBatch(database, items)
		if err != nil {
			s.markRuntimeFailure(database, runID, "The index run could not be read by its owner.")
			indexRunFailed(unit, "read_failed", seam.PhaseReconciliation, "run_unavailable", err)
			return nil, queue, true
		}
		// Items past the byte bound go back to the head of the queue, in order.
		if read < len(items) {
			rest := make([]int64, 0, len(items)-read+len(queue))
			for _, item := range items[read:] {
				rest = append(rest, item.id)
			}
			queue = append(rest, queue...)
		}
		for _, pieces := range batch {
			inputs += len(pieces)
		}
		groups = append(groups, indexBatchGroup{examined: items[:read], ready: ready, inputs: batch, early: early})
	}
	if len(groups) == 0 {
		return nil, queue, false
	}
	first := groups[0].examined[0].id
	stop := unit.Stage("persist")
	_, err := s.persistRunFields(database, runID, func(current *indexRun) { current.CurrentMemoryID, current.UpdatedAt = first, indexNow() })
	stop()
	if err != nil {
		s.markRuntimeFailure(database, runID, "The index run halted because progress could not be persisted.")
		unit.Set("memory_id", first)
		indexRunFailed(unit, "progress_persist_failed", seam.PhaseCommit, "snapshot_save_failed", err)
		return nil, queue, true
	}
	captured := withCapturedEmbedding(withIndexRunTrace(workerContext(ctx, WriterKindIndexWorker, run.RunID), run.RunID), run.Config, &run.Profile)
	return s.launchIndexWave(captured, groups, first), queue, false
}

// finishIndexWave settles a wave whose embedding has ended: its records that
// needed no embedding, then one commit of every vector it got, then each
// record's own outcome.
func (s *IndexService) finishIndexWave(ctx context.Context, st *indexBatchState, database, runID string, w *indexWave, queue []int64) ([]int64, bool) {
	unit := st.unit
	defer w.release()
	embedding := false
	for _, group := range w.groups {
		unit.Count("records_attempted", int64(len(group.ready)+len(group.early)))
		for _, item := range group.examined {
			if recordErr, ok := group.early[item.id]; ok {
				var halt bool
				if queue, halt = s.settleIndexRecord(ctx, st, database, runID, item, recordErr, queue); halt {
					return queue, true
				}
			}
		}
		embedding = embedding || len(group.ready) > 0
	}
	if !embedding {
		return queue, false
	}
	stop := unit.Stage("embed")
	results, err := s.commitIndexWave(database, runID, w)
	stop()
	if err != nil {
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) || ctx.Err() != nil {
			st.abandon()
			st.settle()
			return queue, true
		}
		// commitIndexWave returns an error only for a stop or a failed commit;
		// a record's own refusal is in results.
		s.markRuntimeFailure(database, runID, "The index run halted because an embedding batch could not be persisted.")
		unit.Set("memory_id", w.first)
		indexRunFailed(unit, "embedding_persist_failed", seam.PhaseCommit, "snapshot_save_failed", err)
		return queue, true
	}
	st.committed = true
	for g, group := range w.groups {
		for i, item := range group.ready {
			if results[g][i] == nil {
				continue
			}
			var halt bool
			if queue, halt = s.settleIndexRecord(ctx, st, database, runID, item, results[g][i], queue); halt {
				return queue, true
			}
		}
	}
	return queue, false
}

// settleIndexRecord settles one record whose embedding did not commit, as the
// per-record path in index_worker.go does: a changed or removed record is
// reconciled (and requeued when it changed), a persistence failure or a stop
// ends the attempt, and any other failure is recorded on the target.
func (s *IndexService) settleIndexRecord(ctx context.Context, st *indexBatchState, database, runID string, item indexBatchItem, err error, queue []int64) ([]int64, bool) {
	unit := st.unit
	if indexPersistenceFailure(err) {
		s.markRuntimeFailure(database, runID, "The index run halted because an embedding receipt could not be persisted.")
		unit.Set("memory_id", item.id)
		indexRunFailed(unit, "embedding_persist_failed", seam.PhaseCommit, "snapshot_save_failed", err)
		return queue, true
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) || ctx.Err() != nil {
		st.settle()
		return queue, true
	}
	if indexStale(err) || indexMemoryMissing(err) {
		stop := unit.Stage("reconcile")
		retry, reconcileErr := s.reconcileIndexTarget(ctx, database, runID, item.id, item.revision, false)
		stop()
		if reconcileErr != nil {
			s.checkpointFailed(ctx, unit, st.settle, indexCheckpoint{database, runID, item.id, "reconcile_failed", seam.PhaseReconciliation,
				"reconcile_failed", "The index run could not update the entry for a changed record."}, reconcileErr)
			return queue, true
		}
		st.committed = true
		if retry {
			queue = append(queue, item.id)
		}
		return queue, false
	}
	code, message := indexIssueFromError(err)
	stop := unit.Stage("persist")
	_, persistErr := s.persistTarget(database, runID, item.id, "failed", code, cleanIndexMessage(message))
	stop()
	if persistErr != nil {
		s.markRuntimeFailure(database, runID, "The index run halted because progress could not be persisted.")
		unit.Set("memory_id", item.id)
		indexRunFailed(unit, "failure_persist_failed", seam.PhaseCommit, "snapshot_save_failed", persistErr)
		return queue, true
	}
	st.committed = true
	unit.Count("records_failed", 1)
	unit.Set("last_record_failure_memory_id", item.id)
	st.recordCause = indexRecordCause(err)
	return queue, false
}
