package palace

// index_batch_commit.go — the index worker's batched commit: a bounded group
// of pending targets is embedded one request per record, and one commit
// stores their vectors and settles their targets together. The per-record path
// (semantic_embed.go, then index_reconcile_target.go) made three snapshot
// saves, two copies of the run's target map and one count over every target
// per record; this makes one copy, one count and two saves per batch.

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"time"

	"github.com/jeffpierce/gormlin/internal/diag"
	"github.com/jeffpierce/gormlin/internal/seam"
)

// Each batch is bounded by records and by input bytes (the inputs and vectors
// a batch holds in memory until its commit); a batch always holds
// at least one record, so a single record larger than the byte bound still
// goes alone, as it did before batching. Fixed, not configurable.
const (
	indexBatchRecords = 32
	indexBatchBytes   = 256 << 10
)

// indexBatchItem is one pending target: its memory, the revision the run
// captured and the worker's command for that revision (targetCommandID).
type indexBatchItem struct {
	id       int64
	revision string
	command  string
}

// readIndexBatch reads, under one Store lock, the longest prefix of items that
// fits the batch bounds. early holds a per-item error (missing record, changed
// revision) for items that need no embedding; ready are the items whose inputs
// are returned. used counts the items examined; the rest stay queued.
func (s *IndexService) readIndexBatch(database string, items []indexBatchItem) (ready []indexBatchItem, inputs []string, early map[int64]error, used int, err error) {
	hold := s.store.lockFor("embed_read", database)
	defer hold.unlock()
	engine, err := s.store.readExistingEngineLocked(database)
	if err != nil {
		return nil, nil, nil, 0, semanticError(seam.CodeRouteUnavailable, seam.PhaseRouting, seam.RetryExplicitPolicyOnly, "The named Palace database is unavailable.", "snapshot_unavailable")
	}
	early = map[int64]error{}
	total := 0
	for _, item := range items {
		if len(ready) == indexBatchRecords {
			break
		}
		memory := engine.Memories[item.id]
		if memory == nil {
			early[item.id] = memoryNotFoundWithCause(database, item.id, "memory_missing")
			used++
			continue
		}
		if memory.UpdatedAt.UTC().Format(time.RFC3339Nano) != item.revision {
			early[item.id] = semanticError(seam.CodeGenerationStale, seam.PhaseValidation, seam.RetryAfterUserAction, "The worker target changed before embedding began.", "updated_at_mismatch")
			used++
			continue
		}
		input := memory.Content
		if memory.Subject != "" {
			input = memory.Subject + "\n" + memory.Content
		}
		if len(ready) > 0 && total+len(input) > indexBatchBytes {
			break
		}
		total += len(input)
		ready, inputs = append(ready, item), append(inputs, input)
		used++
	}
	return ready, inputs, early, used, nil
}

// commitIndexBatch stores the vectors of ready (inputs[i] embedded as
// vectors[i]) and marks their targets succeeded, in one frame. A record saved
// again since it was read is left alone and gets a stale error, as the
// per-record commit does; every other entry of the result is nil.
func (s *IndexService) commitIndexBatch(ctx context.Context, database, runID string, ready []indexBatchItem, inputs []string,
	vectors [][]float32, profile seam.PalaceEmbeddingProfile) ([]error, error) {
	writer := s.store.writerStamp(ctx, "EmbedMemory")
	embeddingCommitLockWaited(ctx)
	hold := s.store.lockFor("embed_commit", database)
	defer hold.unlock()
	engine, _, err := s.store.readEngineLocked(database)
	if err != nil {
		return nil, semanticError(seam.CodeRouteUnavailable, seam.PhaseRouting, seam.RetrySafeAfterBackoff, "The named Palace database is unavailable.", "snapshot_unavailable")
	}
	if indexRunCommitRefused(ctx, engine) {
		return nil, context.Canceled
	}
	if err := memoryContext(ctx); err != nil {
		return nil, err
	}
	results := make([]error, len(ready))
	fresh := 0
	for i, item := range ready {
		current := engine.Memories[item.id]
		switch {
		case current == nil:
			results[i] = memoryNotFoundWithCause(database, item.id, "memory_missing")
		case current.UpdatedAt.UTC().Format(time.RFC3339Nano) != item.revision:
			// The vector is of an older text; storing it would mislabel the newer one.
			results[i] = semanticError(seam.CodeGenerationStale, seam.PhaseReconciliation, seam.RetryAfterUserAction, "The memory changed while it was being embedded.", "updated_at_mismatch")
		default:
			fresh++
		}
	}
	if fresh == 0 {
		return results, nil
	}
	c := s.store.shareLocked("embed_commit", database, engine)
	run, _ := c.run(runID)
	touch := stateTouch{command: ready[0].command, run: runID}
	savedAt := time.Now().UTC().Format(time.RFC3339Nano)
	var choices []receiptSlotChoice
	for i, item := range ready {
		if results[i] != nil {
			continue
		}
		current := engine.Memories[item.id]
		target, ok := run.Targets[item.id]
		if !ok {
			return nil, errors.New("index target unavailable")
		}
		updated := detached(*current)
		updated.Vector = append([]float32(nil), vectors[i]...)
		updated.EmbedModel, updated.EmbedModelVersion, updated.EmbedModelDigest = profile.Model, embeddingInputScheme, profile.ModelDigest
		c.memories()[item.id] = &updated
		touch.memories = append(touch.memories, item.id)
		if job, ok := c.next.AutoEmbeds[item.id]; ok && job.UpdatedAt == item.revision {
			job.State, job.Cause = "indexed", ""
			c.autoEmbeds()[item.id] = job
			touch.autoEmbeds = append(touch.autoEmbeds, item.id)
		}
		sum := sha256.Sum256([]byte(inputs[i]))
		receipt := semanticEmbeddingReceipt{CommandID: item.command, Database: database, MemoryID: item.id, SourceUpdatedAt: item.revision,
			InputSHA256: hex.EncodeToString(sum[:]), InputBytes: len(inputs[i]), Profile: profile, SavedAt: savedAt, Writer: stampPtr(writer)}
		choice := s.store.chooseReceiptSlot(c.receipts(), embeddingReceiptKey(receipt.Writer, item.command, profile.Model), receipt)
		c.receipts()[choice.slot] = receipt
		touch.receipts = append(touch.receipts, choice.slot)
		choices = append(choices, choice)
		target.State, target.Code, target.Message = "succeeded", "", ""
		run.Targets[item.id] = target
		delete(run.Issues, item.id)
		touch.runTargets = append(touch.runTargets, item.id)
	}
	recomputeIndexCounts(&run)
	run.CurrentMemoryID, run.UpdatedAt, run.Revision = 0, indexNow(), run.Revision+1
	c.next.IndexRuns[runID] = run
	s.store.engines[database] = c.next
	if _, err := s.store.saveStateLocked(database, frameKindEmbed, engine, touch); err != nil {
		delete(s.store.engines, database)
		return nil, semanticError(seam.CodeCommitConflict, seam.PhaseCommit, seam.RetrySafeAfterBackoff, "The embedding could not be persisted.", "snapshot_save_failed")
	}
	s.changed(database)
	for _, choice := range choices {
		s.store.logReceiptSlotChoice(choice)
	}
	s.store.semanticDiagnostic("info", "palace semantic embed", "action", "embed_batch", "run_id", runID, "database", database,
		"first_memory_id", ready[0].id, "records", len(touch.memories), "model", profile.Model, "dimensions", profile.Dimensions,
		"lock_hold_ms", hold.heldMS(), "outcome", "applied")
	diag.UnitFrom(ctx).Count("records_succeeded", int64(len(touch.memories)))
	return results, nil
}

// embedIndexBatch embeds a hosted embedder's batch in one request (falling
// back to one request per record if that fails), and local Ollama's records
// each in its own /api/embed request,
// then commits every vector it got in one frame. One input per request is the
// embedder's fastest rate on this hardware (measured on vgc records: 14.2
// records/s at 1 input, 12.6 at 4 to 32); the batch exists for the commit,
// whose O(targets) copy and recount it pays once instead of once per record.
// A record the provider refuses fails alone; the rest still commit.
// Cancellation and persistence failures end the whole batch at once.
func (s *IndexService) embedIndexBatch(ctx context.Context, database, runID string, ready []indexBatchItem, inputs []string) ([]error, error) {
	results := make([]error, len(ready))
	var okItems []indexBatchItem
	var okInputs []string
	var okVectors [][]float32
	var okAt []int
	var profile seam.PalaceEmbeddingProfile
	if s.store.embeddingIsRemote(ctx) && len(ready) > 1 {
		// A hosted embedder costs about one round trip per request whatever
		// its input count (32 inputs: 349-699 ms, measured 2026-12-12), so the
		// whole batch goes in one request. If it fails for any reason but
		// cancellation, each record is sent alone below, so one refused
		// record still fails alone.
		vectors, p, err := s.store.generateEmbeddings(ctx, inputs)
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if err == nil {
			return s.commitEmbeddedBatch(ctx, database, runID, ready, inputs, vectors, p, results)
		}
	}
	for i := range ready {
		vectors, p, err := s.store.generateEmbeddings(ctx, inputs[i:i+1])
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) || ctx.Err() != nil {
			if err == nil {
				err = ctx.Err()
			}
			return nil, err
		}
		if err != nil {
			results[i] = err
			continue
		}
		profile = p
		okItems, okInputs, okVectors, okAt = append(okItems, ready[i]), append(okInputs, inputs[i]), append(okVectors, vectors[0]), append(okAt, i)
	}
	if len(okItems) == 0 {
		return results, nil
	}
	if err := memoryContext(ctx); err != nil {
		return nil, err
	}
	committed, err := s.commitIndexBatch(ctx, database, runID, okItems, okInputs, okVectors, profile)
	if err != nil {
		return nil, err
	}
	for j, at := range okAt {
		results[at] = committed[j]
	}
	return results, nil
}

// commitEmbeddedBatch commits a batch whose every record was embedded by one
// request.
func (s *IndexService) commitEmbeddedBatch(ctx context.Context, database, runID string, ready []indexBatchItem, inputs []string,
	vectors [][]float32, profile seam.PalaceEmbeddingProfile, results []error) ([]error, error) {
	if err := memoryContext(ctx); err != nil {
		return nil, err
	}
	committed, err := s.commitIndexBatch(ctx, database, runID, ready, inputs, vectors, profile)
	if err != nil {
		return nil, err
	}
	copy(results, committed)
	return results, nil
}
