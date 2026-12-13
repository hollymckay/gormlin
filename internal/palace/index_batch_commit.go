package palace

// index_batch_commit.go — the index worker's batched commit: a bounded group
// of pending targets is embedded (one request per batch for a hosted embedder,
// up to indexRemoteRequests batches in flight; one request per record for
// local Ollama), and one commit stores their vectors and settles their
// targets together. The per-record path
// (semantic_embed.go, then index_reconcile_target.go) made three snapshot
// saves, two copies of the run's target map and one count over every target
// per record; this makes one copy, one count and two saves per batch.

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"strings"
	"sync"
	"time"

	"github.com/jeffpierce/gormlin/internal/diag"
	"github.com/jeffpierce/gormlin/internal/seam"
)

// Each batch is bounded by records and by input bytes (the inputs and vectors
// a batch holds in memory until its commit); a batch always holds
// at least one record, so a single record larger than the byte bound still
// goes alone, as it did before batching. Fixed, not configurable.
//
// indexRemoteRequests is how many batches a hosted embedder's wave holds in
// flight (measurements at embedIndexWave). A wave holds at most
// indexRemoteRequests x indexBatchBytes of input (4 MiB) and its vectors
// (512 records x 4096 dimensions x 4 bytes = 8 MiB for qwen3-embedding-8b)
// until its one commit.
const (
	indexBatchRecords   = 32
	indexBatchBytes     = 256 << 10
	indexRemoteRequests = 16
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
	// One pass over the receipts finds every slot of this batch's key chains
	// (receiptChains); each record's slot choice then reads only those. The
	// choice per record over the whole map cost O(receipts) each: on vgc, 512
	// records x some 300k receipts per wave.
	keys := make(map[string]bool, fresh)
	for i, item := range ready {
		if results[i] == nil {
			keys[embeddingReceiptKey(stampPtr(writer), item.command, profile.Model)] = true
		}
	}
	chains := receiptChains(c.base.EmbeddingReceipts, keys)
	for i, item := range ready {
		if results[i] != nil {
			continue
		}
		current := engine.Memories[item.id]
		target, ok := run.Targets[item.id]
		if !ok {
			return nil, errors.New("index target unavailable")
		}
		// The old vector is replaced, so it is not copied (on vgc its pages
		// are mostly cold: the copy cost 4.6 s per minute of a run).
		prior := *current
		prior.Vector = nil
		updated := detached(prior)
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
		choice := s.store.chooseReceiptSlot(chains, embeddingReceiptKey(receipt.Writer, item.command, profile.Model), receipt)
		c.receipts()[choice.slot] = receipt
		chains[choice.slot] = receipt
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

// indexBatchGroup is one batch of a wave: the items read (examined), the
// ones whose inputs are ready to embed, and the per-item errors that need no
// embedding (early).
type indexBatchGroup struct {
	examined []indexBatchItem
	ready    []indexBatchItem
	inputs   []string
	early    map[int64]error
}

// indexWave is one wave of batches whose embedding runs in the background:
// launchIndexWave starts it, wait blocks until every request has ended, and
// commitIndexWave commits what it got. Its context is the worker's, plus a
// cancel of its own so a halting worker can end it (indexBatchState.abandon).
type indexWave struct {
	ctx    context.Context
	stop   context.CancelFunc
	groups []indexBatchGroup
	first  int64 // the wave's first record, for a failure's memory_id
	out    []embeddedGroup
	done   chan struct{}
}

type embeddedGroup struct {
	vectors  [][]float32
	results  []error
	profile  seam.PalaceEmbeddingProfile
	profiled bool
	err      error
}

func (w *indexWave) wait()    { <-w.done }
func (w *indexWave) release() { w.stop() }
func (w *indexWave) cancel()  { w.stop() }

// launchIndexWave embeds every group of a wave at once (the embedder's gate
// bounds the requests in flight, embedding_config.go) and returns without
// waiting, so the worker can commit the previous wave meanwhile.
//
// Measured on Fireworks qwen3-embedding-8b, 32 inputs of about 1.4 KB per
// request (tools/fwconc, 2026-12-13): 26 records/s with 1 request in flight,
// 76 with 4, 115 with 8, 191 with 16; no refusals, no rate-limit headers.
// Local Ollama is fastest at one input per request on this hardware (14.2
// records/s at 1 input, 12.6 at 4 to 32), so its wave is one group, embedded
// a record per request.
func (s *IndexService) launchIndexWave(ctx context.Context, groups []indexBatchGroup, first int64) *indexWave {
	ctx, stop := context.WithCancel(ctx)
	w := &indexWave{ctx: ctx, stop: stop, groups: groups, first: first, out: make([]embeddedGroup, len(groups)), done: make(chan struct{})}
	var wg sync.WaitGroup
	for g := range groups {
		if len(groups[g].ready) == 0 {
			continue
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			e := &w.out[g]
			e.vectors, e.results, e.profile, e.profiled, e.err = s.embedIndexGroup(ctx, groups[g].inputs)
		}()
	}
	go func() { wg.Wait(); close(w.done) }()
	return w
}

// commitIndexWave commits every vector an ended wave got in one frame, in
// wave order. results[g][i] is the outcome of w.groups[g].ready[i]. A record
// the provider refused fails alone; the rest still commit. Cancellation and
// persistence failures end the whole wave.
func (s *IndexService) commitIndexWave(database, runID string, w *indexWave) ([][]error, error) {
	results := make([][]error, len(w.groups))
	var items []indexBatchItem
	var inputs []string
	var vectors [][]float32
	var at [][2]int
	var profile seam.PalaceEmbeddingProfile
	profiled := false
	for g, group := range w.groups {
		if w.out[g].err != nil {
			return nil, w.out[g].err
		}
		results[g] = make([]error, len(group.ready))
		for i, item := range group.ready {
			if w.out[g].results[i] != nil {
				results[g][i] = w.out[g].results[i]
				continue
			}
			items, inputs, vectors = append(items, item), append(inputs, group.inputs[i]), append(vectors, w.out[g].vectors[i])
			at = append(at, [2]int{g, i})
		}
		if w.out[g].profiled && !profiled {
			profile, profiled = w.out[g].profile, true
		}
	}
	if len(items) == 0 {
		return results, nil
	}
	if err := memoryContext(w.ctx); err != nil {
		return nil, err
	}
	committed, err := s.commitIndexBatch(w.ctx, database, runID, items, inputs, vectors, profile)
	if err != nil {
		return nil, err
	}
	for k, a := range at {
		results[a[0]][a[1]] = committed[k]
	}
	return results, nil
}

// embedIndexGroup embeds one batch's inputs. A hosted embedder gets the whole
// batch in one request. If that is refused for a reason of its own (not a rate
// limit or an outage), each input is sent alone, so one refused record fails
// alone. A rate limit or outage that outlasts the retries (embedRemoteRetrying)
// fails every record of the batch with its cause: sending them one by one would
// only repeat the refusal 32 times. Local Ollama gets one input per request.
// err is set only for cancellation; vectors[i] is set where results[i] is nil.
func (s *IndexService) embedIndexGroup(ctx context.Context, inputs []string) (vectors [][]float32, results []error, profile seam.PalaceEmbeddingProfile, profiled bool, err error) {
	vectors, results = make([][]float32, len(inputs)), make([]error, len(inputs))
	remote := s.store.embeddingIsRemote(ctx)
	if remote && len(inputs) > 1 {
		got, p, batchErr := s.embedRemoteRetrying(ctx, inputs)
		if ctx.Err() != nil {
			return nil, nil, profile, false, ctx.Err()
		}
		if batchErr == nil {
			return got, results, p, true, nil
		}
		if remoteOutage(batchErr) {
			for i := range results {
				results[i] = batchErr
			}
			return vectors, results, profile, false, nil
		}
	}
	for i := range inputs {
		var got [][]float32
		var p seam.PalaceEmbeddingProfile
		var oneErr error
		if remote {
			got, p, oneErr = s.embedRemoteRetrying(ctx, inputs[i:i+1])
		} else {
			got, p, oneErr = s.store.generateEmbeddings(ctx, inputs[i:i+1])
		}
		if errors.Is(oneErr, context.Canceled) || errors.Is(oneErr, context.DeadlineExceeded) || ctx.Err() != nil {
			if ctx.Err() != nil {
				oneErr = ctx.Err()
			}
			return nil, nil, profile, false, oneErr
		}
		if oneErr != nil {
			results[i] = oneErr
			continue
		}
		vectors[i], profile, profiled = got[0], p, true
	}
	return vectors, results, profile, profiled, nil
}

// indexRemoteRetryDelays are the waits before each resend of a hosted request
// that met a rate limit or an outage (remoteOutage): four tries in all over
// about 7 s. Fixed, not configurable.
var indexRemoteRetryDelays = []time.Duration{time.Second, 2 * time.Second, 4 * time.Second}

// embedRemoteRetrying sends inputs to the hosted embedder and resends them
// after each of indexRemoteRetryDelays while the refusal is a rate limit or an
// outage. Every try is its own ledger request.
func (s *IndexService) embedRemoteRetrying(ctx context.Context, inputs []string) ([][]float32, seam.PalaceEmbeddingProfile, error) {
	vectors, profile, err := s.store.generateEmbeddings(ctx, inputs)
	for _, delay := range indexRemoteRetryDelays {
		if err == nil || !remoteOutage(err) || ctx.Err() != nil {
			break
		}
		timer := time.NewTimer(delay)
		select {
		case <-ctx.Done():
			timer.Stop()
			return nil, profile, ctx.Err()
		case <-timer.C:
		}
		vectors, profile, err = s.store.generateEmbeddings(ctx, inputs)
	}
	return vectors, profile, err
}

// remoteOutage reports a hosted refusal that says nothing about the inputs: a
// rate limit (HTTP 429), a host error (HTTP 5xx) or no answer at all
// (providerhost palace_embedder.go causes).
func remoteOutage(err error) bool {
	var typed seam.TypedError
	if !errors.As(err, &typed) {
		return false
	}
	cause := typed.UnderlyingCause.Type
	return cause == "embedding_http_429" || cause == "embedding_transport" || strings.HasPrefix(cause, "embedding_http_5")
}
