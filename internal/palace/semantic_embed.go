package palace

import (
	"context"
	"errors"
	"strconv"
	"time"

	"github.com/jeffpierce/gormlin/internal/seam"
)

// operatorEmbedAttempts bounds how often an operator or agent embed re-reads a
// memory that was saved again while its vector was being generated.
const operatorEmbedAttempts = 3

// EmbedMemory embeds the current saved record. If the record is saved again
// while the provider runs, the newest version is embedded instead (gormlin:189:
// the write lands on the latest version); the stale vector is never stored.
func (s *Store) EmbedMemory(ctx context.Context, in seam.PalaceEmbedRequest) (seam.PalaceEmbedReceipt, error) {
	return s.embedMemory(ctx, in, "")
}

// Workers supply the revision bound to their job and keep their stale-skip
// (gormlin:190); provider work runs outside the Store lock, so both paths
// recheck the captured revision before persisting.
func (s *Store) embedMemory(ctx context.Context, in seam.PalaceEmbedRequest, workerRevision string) (seam.PalaceEmbedReceipt, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if s == nil {
		return seam.PalaceEmbedReceipt{}, semanticError(seam.CodeRouteUnavailable, seam.PhaseRouting, seam.RetryExplicitPolicyOnly, "The Palace semantic service is unavailable.", "store_unavailable")
	}
	if err := memoryContext(ctx); err != nil {
		return seam.PalaceEmbedReceipt{}, err
	}
	if err := validSemanticEmbed(in); err != nil {
		return seam.PalaceEmbedReceipt{}, semanticError(seam.CodeProtocolUnqualified, seam.PhaseValidation, seam.RetryNever, "The semantic embed request is invalid.", err.Error())
	}
	writer := s.writerStamp(ctx, "EmbedMemory")
	for attempt := 1; ; attempt++ {
		receipt, moved, err := s.embedAttempt(ctx, in, workerRevision, writer, attempt == operatorEmbedAttempts)
		if err != nil || !moved {
			return receipt, err
		}
		s.semanticDiagnostic("info", "palace semantic embed", "action", "embed", "command_id", in.CommandID, "database", in.Database, "memory_id", in.MemoryID,
			"embedded_updated_at", receipt.SourceUpdatedAt, "attempt", attempt, "outcome", "re_embedding_latest", "cause", "memory_saved_during_embedding")
	}
}

// embeddingCommitLockWaited runs after the pre-lock caller check and before the
// commit takes the Store lock. It does nothing in the product; a test cancels
// the caller in exactly that window (semantic_embed_cancel_test.go), which is
// otherwise unschedulable, so the under-lock check is not exercised only by hope.
var embeddingCommitLockWaited = func(context.Context) {}

// embedAttempt embeds the record as stored now. moved reports that the record
// was saved again before the vector could be stored; an operator embed then
// tries again with the newest version, up to operatorEmbedAttempts.
func (s *Store) embedAttempt(ctx context.Context, in seam.PalaceEmbedRequest, workerRevision string, writer seam.WriterStamp, last bool) (seam.PalaceEmbedReceipt, bool, error) {
	read := s.lockFor("embed_read", in.Database)
	engine, err := s.readExistingEngineLocked(in.Database)
	if err != nil {
		read.unlock()
		return seam.PalaceEmbedReceipt{}, false, semanticError(seam.CodeRouteUnavailable, seam.PhaseRouting, seam.RetryExplicitPolicyOnly, "The named Palace database is unavailable.", "snapshot_unavailable")
	}
	memory := engine.Memories[in.MemoryID]
	if memory == nil {
		read.unlock()
		// The typed not-found error carries memory_missing to the caller; a bad id
		// is the caller's to act on, so no log line (gormlin:284, jeff:167).
		return seam.PalaceEmbedReceipt{}, false, memoryNotFoundWithCause(in.Database, in.MemoryID, "memory_missing")
	}
	sourceUpdatedAt := memory.UpdatedAt.UTC().Format(time.RFC3339Nano)
	if workerRevision != "" && sourceUpdatedAt != workerRevision {
		read.unlock()
		return seam.PalaceEmbedReceipt{}, false, semanticError(seam.CodeGenerationStale, seam.PhaseValidation, seam.RetryAfterUserAction, "The worker target changed before embedding began.", "updated_at_mismatch")
	}
	subject, content := memory.Subject, memory.Content
	read.unlock()

	inputs := embeddingPieceInputs(subject, content)
	ctx = context.WithValue(ctx, embeddingTraceKey{}, embeddingTrace{PalaceEmbedRequest: in, sourceUpdatedAt: sourceUpdatedAt})
	vectors, profile, err := s.embedPieces(ctx, inputs)
	if err != nil {
		return seam.PalaceEmbedReceipt{}, false, err
	}
	for _, vector := range vectors {
		if !validEmbeddingVector(vector) || profile.InputScheme != embeddingInputScheme || profile.Model == "" || profile.Dimensions != len(vector) {
			return seam.PalaceEmbedReceipt{}, false, semanticError(seam.CodeProviderRejected, seam.PhaseProvider, seam.RetryCauseDependent, "The embedding provider returned an unusable result.", "invalid_embedding_result")
		}
	}
	if err := memoryContext(ctx); err != nil {
		return seam.PalaceEmbedReceipt{}, false, err
	}
	// That check cannot see a cancellation that arrives while this attempt
	// waits for the Store lock; the commit checks the caller again under it.
	embeddingCommitLockWaited(ctx)

	hold := s.lockFor("embed_commit", in.Database)
	defer hold.unlock()
	engine, source, err := s.readEngineLocked(in.Database)
	if err != nil {
		return seam.PalaceEmbedReceipt{}, false, semanticError(seam.CodeRouteUnavailable, seam.PhaseRouting, seam.RetrySafeAfterBackoff, "The named Palace database is unavailable.", "snapshot_unavailable")
	}
	if indexRunCommitRefused(ctx, engine) {
		s.semanticDiagnostic("info", "palace semantic embed", "action", "embed", "command_id", in.CommandID, "database", in.Database, "memory_id", in.MemoryID, "source_updated_at", sourceUpdatedAt, "outcome", "skipped", "cause", "index_run_not_running")
		return seam.PalaceEmbedReceipt{}, false, context.Canceled
	}
	if err := memoryContext(ctx); err != nil {
		// The commit decision, under the lock it commits under: a direct operator
		// embed whose caller cancelled during the lock wait does not write a
		// vector nobody is waiting for (senior re-review of 3707bd181, medium).
		// An index worker still leaves through its run state above; this catches
		// the caller's own cancellation. Nothing below has written yet.
		cause := "caller_cancelled"
		if errors.Is(err, context.DeadlineExceeded) {
			cause = "caller_deadline"
		}
		s.semanticDiagnostic("info", "palace semantic embed", "action", "embed", "command_id", in.CommandID, "database", in.Database, "memory_id", in.MemoryID, "source_updated_at", sourceUpdatedAt, "outcome", "skipped", "cause", cause)
		return seam.PalaceEmbedReceipt{}, false, err
	}
	current := engine.Memories[in.MemoryID]
	currentUpdatedAt := ""
	if current != nil {
		currentUpdatedAt = current.UpdatedAt.UTC().Format(time.RFC3339Nano)
	}
	if currentUpdatedAt != sourceUpdatedAt {
		// The vector is of an older text; storing it would mislabel the newer one.
		const cause = "updated_at_mismatch"
		if workerRevision != "" {
			s.semanticDiagnostic("info", "palace semantic embed", "action", "embed", "command_id", in.CommandID, "database", in.Database, "memory_id", in.MemoryID, "source_updated_at", sourceUpdatedAt, "current_updated_at", currentUpdatedAt, "outcome", "skipped", "cause", cause)
			return seam.PalaceEmbedReceipt{}, false, semanticError(seam.CodeGenerationStale, seam.PhaseReconciliation, seam.RetryAfterUserAction, "The memory changed while it was being embedded.", cause)
		}
		if current == nil {
			return seam.PalaceEmbedReceipt{}, false, memoryNotFoundWithCause(in.Database, in.MemoryID, "memory_missing")
		}
		skip := seam.PalaceEmbedReceipt{CommandID: in.CommandID, Database: in.Database, MemoryID: in.MemoryID, SourceUpdatedAt: sourceUpdatedAt, SkipCause: "memory_still_changing"}
		if last {
			// Every save queues its own automatic embedding, so the newest text is still indexed.
			s.semanticDiagnostic("info", "palace semantic embed", "action", "embed", "command_id", in.CommandID, "database", in.Database, "memory_id", in.MemoryID, "source_updated_at", sourceUpdatedAt, "current_updated_at", currentUpdatedAt, "outcome", "skipped", "cause", skip.SkipCause, "effect", "newest_version_left_to_automatic_embedding")
			return skip, false, nil
		}
		return skip, true, nil
	}
	c := s.shareLocked("embed_commit", in.Database, engine)
	candidate := c.next
	updated := detached(*candidate.Memories[in.MemoryID])
	replacedVector := len(updated.Vector) > 0
	updated.Vector, updated.PieceVectors = vectors[0], nil
	if len(vectors) > 1 {
		updated.PieceVectors = vectors[1:]
	}
	updated.EmbedModel = profile.Model
	updated.EmbedModelVersion = embeddingInputScheme
	updated.EmbedModelDigest = profile.ModelDigest
	c.memories()[in.MemoryID] = &updated
	touch := stateTouch{command: in.CommandID, memories: []int64{in.MemoryID}}
	if job, ok := candidate.AutoEmbeds[in.MemoryID]; ok && job.UpdatedAt == sourceUpdatedAt {
		job.State, job.Cause = "indexed", ""
		c.autoEmbeds()[in.MemoryID] = job
		touch.autoEmbeds = []int64{in.MemoryID}
	}
	savedAt := time.Now().UTC().Format(time.RFC3339Nano)
	inputBytes, inputDigest := embeddingInputsFingerprint(inputs)
	receipt := semanticEmbeddingReceipt{CommandID: in.CommandID, Database: in.Database, MemoryID: in.MemoryID,
		SourceUpdatedAt: sourceUpdatedAt, InputSHA256: inputDigest, InputBytes: inputBytes, Profile: profile, SavedAt: savedAt, Writer: stampPtr(writer)}
	slotChoice := s.chooseReceiptSlot(c.receipts(), embeddingReceiptKey(receipt.Writer, in.CommandID, profile.Model), receipt)
	receiptKey := slotChoice.slot
	c.receipts()[receiptKey] = receipt
	touch.receipts = []string{receiptKey}
	learnFirstProfileInCommit(ctx, c, in, profile)
	s.engines[in.Database] = candidate
	commit, err := s.saveStateLocked(in.Database, frameKindEmbed, engine, touch)
	if err != nil {
		delete(s.engines, in.Database)
		s.semanticDiagnostic("error", "palace semantic embed", "action", "embed", "command_id", in.CommandID, "database", in.Database, "memory_id", in.MemoryID, "source_updated_at", receipt.SourceUpdatedAt, "config_revision", profile.ConfigRevision, "model", profile.Model, "model_digest", profile.ModelDigest, "input_sha256", receipt.InputSHA256, "input_bytes", receipt.InputBytes, "saved_at", receipt.SavedAt, "stored_key", receiptKey, "engine_source", source, "lock_hold_ms", hold.heldMS(), "outcome", "failed", "cause", "snapshot_save_failed", "error", err.Error())
		return seam.PalaceEmbedReceipt{}, false, semanticError(seam.CodeCommitConflict, seam.PhaseCommit, seam.RetrySafeAfterBackoff, "The embedding could not be persisted.", "snapshot_save_failed")
	}
	s.semanticDiagnostic("info", "palace semantic embed", "action", "embed", "command_id", in.CommandID, "database", in.Database, "memory_id", in.MemoryID, "source_updated_at", receipt.SourceUpdatedAt, "replaced_updated_at", currentUpdatedAt, "replaced_vector", replacedVector, "config_revision", profile.ConfigRevision, "model", profile.Model, "model_digest", profile.ModelDigest, "dimensions", profile.Dimensions, "input_sha256", receipt.InputSHA256, "input_bytes", receipt.InputBytes, "saved_at", receipt.SavedAt, "engine_source", source, "lock_hold_ms", hold.heldMS(), "persisted", commit.persisted, "wal_sequence", commit.sequence, "outcome", "applied")
	// The slot lines say the receipt was replaced or stored; only a durable frame makes that true.
	s.logReceiptSlotChoice(slotChoice)
	return semanticReceiptWire(receipt), false, nil
}

// embedPieces embeds a memory's piece inputs (embeddingPieceInputs), one
// vector per input. One piece goes through generateEmbedding, as every embed
// did before pieces; several go indexBatchInputs per request, in order. Every
// request's vectors must share one profile, or the memory would hold vectors
// of two models.
func (s *Store) embedPieces(ctx context.Context, inputs []string) ([][]float32, seam.PalaceEmbeddingProfile, error) {
	if len(inputs) == 1 {
		vector, profile, err := s.generateEmbedding(ctx, inputs[0])
		if err != nil {
			return nil, profile, err
		}
		return [][]float32{vector}, profile, nil
	}
	var profile seam.PalaceEmbeddingProfile
	vectors := make([][]float32, 0, len(inputs))
	for lo := 0; lo < len(inputs); lo += indexBatchInputs {
		got, p, err := s.generateEmbeddings(ctx, inputs[lo:min(lo+indexBatchInputs, len(inputs))])
		if err != nil {
			return nil, p, err
		}
		if lo > 0 && (p.Model != profile.Model || p.Dimensions != profile.Dimensions) {
			return nil, p, semanticError(seam.CodeProviderRejected, seam.PhaseProvider, seam.RetryCauseDependent, "The embedding provider changed models while embedding one memory.", "embedding_profile_changed")
		}
		profile = p
		vectors = append(vectors, got...)
	}
	return vectors, profile, nil
}

// embeddingReceiptKey keys an embedding receipt by writer, command_id and the
// canonical embedding model (canonicalEmbeddingModel, so "m" and "m:latest" share
// a key): an embed of one command_id under another model adds a receipt and
// never replaces the first model's, which the cohort pin may be standing on
// (receipt_retention.go); the same command re-run under the same model still
// replaces its own. The model is length prefixed ahead of receiptKeyFor's key
// (the only (writer, command_id) encoder), so no two triples encode alike.
// Nothing parses a key: receipts written before this (bare command ids, "w1:"
// keys) stay valid and are only read through the map's values.
func embeddingReceiptKey(writer *seam.WriterStamp, commandID, model string) string {
	model = canonicalEmbeddingModel(model)
	return "e1:" + strconv.Itoa(len(model)) + ":" + model + ":" + receiptKeyFor(writer, commandID)
}

// receiptCollisionSuffix joins a receipt key to its disambiguation counter.
const receiptCollisionSuffix = "#model-collision:"

// chooseReceiptSlot decides the key the new embedding receipt is written
// under, and logs nothing: the DEBUG lines about the choice are printed by the
// caller, once the receipt is durably saved (logReceiptSlotChoice).
//
// Key strings alias: a legacy receipt is keyed by a bare command_id (any
// string), and a disambiguated key is itself the ordinary key of another
// command_id that ends in "#model-collision:N". So the write decides by the
// receipt in the slot, never by the key's spelling: it lands only in a slot that
// holds the SAME logical receipt (otherReceiptReason == "": writer, command id,
// canonical model) or, only when no slot of the chain (key, then
// key+"#model-collision:N" for N >= 1) holds it, in the chain's first empty slot.
// The chain is not contiguous: a trimming checkpoint (receipt_retention.go)
// drops receipts anywhere in it, and the own slot left can sit at an N above
// len(receipts), so the own slot is found by one pass over the map
// (ownReceiptSlots), never by a probe that stops at a hole (k_review3). With
// several own copies (written by c47181f4c) the lowest N is replaced. The slot
// depends only on the map's contents, so it is deterministic. The caller
// records the returned key in the state frame's touch list.
//
// Cost, under the Store lock on every embed: the pass is O(len(receipts)) with
// a prefix compare per key, the same order as the maps.Clone this commit's
// c.receipts() already made of the map (engine_cow.go ownMap). len(receipts) is
// at most each model's pinned receipt plus receiptDebugTail (64) after a
// checkpoint trim (receipt_retention.go), plus one per embed since; a
// wal_size checkpoint trims once the journal passes max(16 MiB, snapshot/4)
// (checkpointWALLimit, journal_checkpoint_offlock.go), and an abandoned or
// failed trim leaves the receipts to the next checkpoint. The keys of other own
// copies are collected, and later sorted, only when palace DEBUG is on
// (palaceDebugEnabled: boot's diag handler answers Enabled true for every module).
//
// Termination: the pass ranges over a finite map once; firstFreeReceiptSlot
// returns by n == len(receipts) (see there).
func (s *Store) chooseReceiptSlot(receipts map[string]semanticEmbeddingReceipt, key string, next semanticEmbeddingReceipt) receiptSlotChoice {
	debug := s != nil && palaceDebugEnabled(context.Background(), s.log)
	own := ownReceiptSlots(receipts, key, next, debug)
	free, freeN := firstFreeReceiptSlot(receipts, key)
	slot := free
	if own.slot != "" {
		slot = own.slot
	}
	choice := receiptSlotChoice{slot: slot, key: key, own: own, free: free, freeN: freeN, next: next}
	if existing, taken := receipts[key]; taken {
		choice.refused, choice.holder = otherReceiptReason(existing, next), existing
	}
	return choice
}

// otherReceiptReason says why existing is not the same logical receipt as next
// ("" when it is): another canonical model, another writer identity (the
// principal receiptKeyFor encodes; a nil writer is legacy and matches only
// legacy), or another command id.
func otherReceiptReason(existing, next semanticEmbeddingReceipt) string {
	switch {
	case canonicalEmbeddingModel(existing.Profile.Model) != canonicalEmbeddingModel(next.Profile.Model):
		return "other_model"
	case (existing.Writer == nil) != (next.Writer == nil),
		existing.Writer != nil && receiptPrincipal(*existing.Writer) != receiptPrincipal(*next.Writer):
		return "other_writer"
	case existing.CommandID != next.CommandID:
		return "other_command"
	}
	return ""
}

var _ seam.PalaceSemanticService = (*Store)(nil)
