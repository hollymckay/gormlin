package palace

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jeffpierce/gormlin/internal/seam"
)

func (s *Store) MutateMemory(ctx context.Context, in seam.PalaceMemoryMutation) (seam.PalaceMemoryReceipt, error) {
	if s == nil {
		return seam.PalaceMemoryReceipt{}, memoryError(seam.CodeRouteUnavailable, seam.PhaseRouting, seam.RetryExplicitPolicyOnly, "The Palace memory service is unavailable.", "store_unavailable")
	}
	if err := memoryContext(ctx); err != nil {
		return seam.PalaceMemoryReceipt{}, err
	}
	if err := validateMemoryRequest(in); err != nil {
		return seam.PalaceMemoryReceipt{}, memoryError(seam.CodeProtocolUnqualified, seam.PhaseValidation, seam.RetryNever, "The memory mutation is invalid.", err.Error())
	}
	if err := s.ensureWritableDatabase(ctx, in); err != nil {
		return seam.PalaceMemoryReceipt{}, err
	}
	writer := s.writerStamp(ctx, "MutateMemory")
	hold := s.lockFor("memory_"+string(in.Action), in.Database)
	wake := false
	defer func() {
		owner := s.autoIndex
		hold.unlock()
		if wake && owner != nil {
			owner.wakeAuto(in.Database)
		}
	}()
	engine, source, err := s.readEngineLocked(in.Database)
	if err != nil {
		return seam.PalaceMemoryReceipt{}, s.memoryDatabaseError(in.CommandID, in.Database, string(in.Action), in.Memory.ID, err)
	}
	if err := memoryContext(ctx); err != nil {
		return seam.PalaceMemoryReceipt{}, err
	}
	now := time.Now().UTC()
	// Every outcome writes the memory map and the automatic job; a delete and
	// copy_forward write edge rows too. Nothing else is copied (engine_cow.go).
	c := s.shareLocked("memory_"+string(in.Action), in.Database, engine)
	candidate := c.next
	c.memories()
	c.autoEmbeds()
	if in.Action == "delete" || in.Action == "copy_forward" {
		c.edges()
	}
	var result Memory
	contentMode := "n/a"
	var fieldModes []any // keywords/tags/foundational kept|replaced, logged with the receipt
	// The write lands on the entry as stored now (gormlin:189: no version
	// precondition); replaced is the version it overwrites, for the receipt and log.
	replaced := ""
	copySourceID := in.Memory.ID
	if stored := candidate.Memories[in.Memory.ID]; in.Memory.ID != 0 && stored != nil {
		replaced = stored.UpdatedAt.UTC().Format(time.RFC3339Nano)
	}
	if in.Action == "save" || in.Action == "edit" || in.Action == "copy_forward" {
		contentMode = "replaced"
		if in.Action == "copy_forward" {
			source := candidate.Memories[in.Memory.ID]
			if source == nil {
				result, err = Memory{}, memoryNotFound(in.Database, in.Memory.ID)
			} else {
				in.Memory = seam.PalaceMemory{MemoryType: source.MemoryType, Subject: source.Subject, Content: source.Content, Keywords: append([]string(nil), source.Keywords...), Tags: append([]string(nil), source.Tags...), Foundational: source.Foundational}
				contentMode = "copied"
			}
		} else if in.Action == "edit" {
			current := candidate.Memories[in.Memory.ID]
			if current == nil {
				result, err = Memory{}, memoryNotFound(in.Database, in.Memory.ID)
			} else {
				before := current.Content
				updated, editErr := applyMemoryEdits(before, in.Edits)
				if editErr != nil {
					result, err = Memory{}, memoryEditRefusal(editErr.Error(), "edit_search_match")
				} else if updated == "" {
					result, err = Memory{}, memoryEditRefusal("edit result would be empty", "edit_empty_result")
				} else if len([]byte(updated)) > seam.PalaceMemoryMaxContentBytes {
					result, err = Memory{}, memoryEditRefusal("edit result exceeds the 8 MiB content limit", "edit_size_limit")
				} else {
					in.Memory = seam.PalaceMemory{ID: current.ID, MemoryType: current.MemoryType, Subject: current.Subject, Content: updated, Keywords: append([]string(nil), current.Keywords...), Tags: append([]string(nil), current.Tags...), Foundational: current.Foundational, Archived: current.IsArchived}
					contentMode = "edited"
				}
			}
		}
		if in.Action == "copy_forward" {
			in.Memory.ID = 0
		}
		if err == nil && in.Memory.ID == 0 {
			contentMode = "new"
		} else if err == nil {
			fieldModes = keepStoredFields(&in, candidate.Memories[in.Memory.ID])
		}
		if err == nil && in.Memory.ID != 0 && in.KeepContent {
			// Omitted content keeps the stored body byte-for-byte; a missing entry falls through to saveMemoryCandidate's not-found.
			contentMode = "kept"
			if current := candidate.Memories[in.Memory.ID]; current != nil {
				in.Memory.Content = current.Content
			}
		}
		if err == nil {
			result, err = saveMemoryCandidate(candidate, in.Memory, now, writer)
		}
		if err == nil && (in.Action == "edit" || in.Action == "copy_forward") {
			original := engine.Memories[copySourceID]
			result.Keywords, result.Tags = cloneMemoryStrings(original.Keywords), cloneMemoryStrings(original.Tags)
			candidate.Memories[result.ID].Keywords, candidate.Memories[result.ID].Tags = cloneMemoryStrings(original.Keywords), cloneMemoryStrings(original.Tags)
		}
		if err == nil && in.Action == "copy_forward" {
			if revision, revisionErr := nextGraphRevision(candidate); revisionErr != nil {
				err = revisionErr
			} else {
				edge := &Edge{SourceID: result.ID, TargetID: copySourceID, RelationType: RelationSupersedes, Class: EdgeClassSemantic, Strength: 1, CreatedAt: now, CreatedBy: "palace.memory.copy_forward", AuthoredBy: stampPtr(writer)}
				candidate.OutEdges[edge.SourceID] = append(candidate.OutEdges[edge.SourceID], edge)
				candidate.InEdges[edge.TargetID] = append(candidate.InEdges[edge.TargetID], edge)
				candidate.GraphRevision = revision
			}
		}
	} else {
		result, err = deleteMemoryCandidate(candidate, in.Memory.ID)
	}
	if err == nil && (in.Action == "save" || in.Action == "edit" || in.Action == "copy_forward") {
		err = s.guardAgentsWrite(writer, in.Database, engine.Memories[result.ID], result)
	}
	if err == nil && (in.Action == "save" || in.Action == "copy_forward") {
		err = s.guardAgentDefUnique(writer, in.Database, engine.Memories, engine.Memories[result.ID], result)
	}
	if err != nil {
		notFoundID := in.Memory.ID
		if in.Action == "copy_forward" {
			notFoundID = copySourceID
		}
		err = stampMemoryNotFound(err, in.Database, notFoundID)
		var stale seam.TypedError
		if errors.As(err, &stale) {
			cause := string(stale.Code)
			if stale.UnderlyingCause.Type == causeMemoryNotFound {
				cause = causeMemoryNotFound
			}
			s.memoryDiagnostic("error", in.CommandID, in.Database, string(in.Action), in.Memory.ID, replaced, "", "rejected", cause, append([]any{"content", contentMode}, fieldModes...)...)
		}
		return seam.PalaceMemoryReceipt{}, err
	}
	if in.Action == "save" || in.Action == "edit" || in.Action == "copy_forward" {
		candidate.AutoEmbeds[result.ID] = autoEmbedJob{UpdatedAt: result.UpdatedAt.UTC().Format(time.RFC3339Nano), State: "queued", CommandID: autoEmbedCommandID(in.Database, result.ID, result.UpdatedAt.UTC().Format(time.RFC3339Nano))}
	} else {
		delete(candidate.AutoEmbeds, result.ID)
	}
	cite, citeFrame, err := s.stageCitationEdgesLocked(in.Database, engine, candidate, result.ID, now, writer, c.edges)
	if err != nil {
		return seam.PalaceMemoryReceipt{}, err
	}
	receipt := memoryMutationReceipt{CommandID: in.CommandID, Database: in.Database, Action: string(in.Action), SavedAt: now.Format(time.RFC3339Nano), Memory: detached(result), Writer: stampPtr(writer), ReplacedUpdatedAt: replaced}
	if err := memoryContext(ctx); err != nil {
		return seam.PalaceMemoryReceipt{}, err
	}
	frameAction := string(in.Action)
	if frameAction == "edit" {
		frameAction = "save"
	}
	frame := journalFrame{Action: frameAction, Memory: detached(result), MemoryOperator: true, CommandID: in.CommandID, CitationEdges: citeFrame}
	if in.Action == "save" || in.Action == "edit" {
		job := candidate.AutoEmbeds[result.ID]
		frame.AutoEmbed = &job
	}
	var persistErr error
	if in.Action == "copy_forward" {
		old := s.engines[in.Database]
		s.engines[in.Database] = candidate
		persistErr = s.checkpointLocked(in.Database, "copy_forward")
		if persistErr != nil {
			s.engines[in.Database] = old
		}
	} else {
		persistErr = s.appendMemoryJournalLocked(in.Database, engine, candidate, frame)
	}
	if persistErr != nil {
		s.memoryDiagnostic("error", in.CommandID, in.Database, string(in.Action), result.ID, replaced, "", "failed", persistErr.Error(), "engine_source", source, "lock_hold_ms", hold.heldMS())
		cause := "journal_append_failed"
		if in.Action == "copy_forward" {
			cause = "copy_checkpoint_failed"
		}
		return seam.PalaceMemoryReceipt{}, seam.TypedError{Code: seam.CodeCommitConflict, Phase: seam.PhaseCommit, Retryability: seam.RetrySafeAfterBackoff,
			Fallback: seam.FallbackNever, Resumption: seam.ResumptionNone, Presentation: seam.PresentationUserAction,
			Message: "The memory change could not be persisted: " + persistErr.Error(), UnderlyingCause: seam.UnderlyingCause{Source: "internal/palace", Type: cause, Message: persistErr.Error()}}
	}
	s.memoryDiagnostic("info", in.CommandID, in.Database, string(in.Action), result.ID, replaced, result.UpdatedAt.UTC().Format(time.RFC3339Nano), "applied", "journal_persisted", append([]any{"content", contentMode, "content_bytes", len(result.Content), "engine_source", source, "lock_hold_ms", hold.heldMS()}, fieldModes...)...)
	s.writerDecision("memory_"+string(in.Action), in.Database, in.CommandID, writer)
	out := s.memoryReceiptWire(receipt)
	out.CitationEdges = s.settleCitationEdgesLocked(in.CommandID, string(in.Action), cite, writer, now)
	embeddingState, embeddingCause := autoEmbedReceiptState(candidate, receipt)
	out.EmbeddingState, out.EmbeddingCause = seam.PalaceEmbeddingState(embeddingState), embeddingCause
	wake = in.Action == "save" || in.Action == "edit" || in.Action == "copy_forward"
	if wake {
		s.semanticDiagnostic("info", "palace automatic embedding admission", "action", "auto_embed_queue", "command_id", in.CommandID, "database", in.Database, "memory_id", result.ID, "updated_at", out.Memory.UpdatedAt, "outcome", "queued")
	}
	return out, nil
}

func saveMemoryCandidate(engine *snapshotData, in seam.PalaceMemory, now time.Time, writer seam.WriterStamp) (Memory, error) {
	if in.ID == 0 {
		id, allocErr := allocateMemoryID(engine)
		if allocErr != nil {
			return Memory{}, memoryError(seam.CodeCommitConflict, seam.PhaseCommit, seam.RetryNever, "No memory identity is available.", "memory_id_exhausted")
		}
		memory := Memory{ID: id, CreatedAt: now, UpdatedAt: now, MemoryType: in.MemoryType, Subject: in.Subject, Content: in.Content,
			Keywords: append([]string(nil), in.Keywords...), Tags: append([]string(nil), in.Tags...), Foundational: in.Foundational, IsArchived: in.Archived,
			CreatedBy: stampPtr(writer), UpdatedBy: stampPtr(writer)}
		engine.Memories[id] = &memory
		return memory, nil
	}
	current := engine.Memories[in.ID]
	if current == nil {
		return Memory{}, memoryNotFound("", in.ID)
	}
	memory := detached(*current)
	// An update that leaves subject or memory_type empty keeps the stored one:
	// an agent_def is found by its subject, so blanking it would lose the agent.
	if in.Subject == "" {
		in.Subject = memory.Subject
	}
	if in.MemoryType == "" {
		in.MemoryType = memory.MemoryType
	}
	textChanged := memory.Subject != in.Subject || memory.Content != in.Content
	memory.MemoryType, memory.Subject, memory.Content = in.MemoryType, in.Subject, in.Content
	memory.Keywords, memory.Tags = append([]string(nil), in.Keywords...), append([]string(nil), in.Tags...)
	memory.Foundational, memory.IsArchived, memory.UpdatedAt = in.Foundational, in.Archived, now
	memory.UpdatedBy = stampPtr(writer) // CreatedBy is kept as stored, nil for a legacy row
	if textChanged {
		memory.Vector, memory.PieceVectors = nil, nil
		memory.EmbedModel, memory.EmbedModelVersion, memory.EmbedModelDigest = "", "", ""
	}
	engine.Memories[memory.ID] = &memory
	return memory, nil
}

const maxMemoryID int64 = 1<<63 - 1

func allocateMemoryID(engine *snapshotData) (int64, error) {
	id := engine.NextID
	if id < 1 {
		id = 1
	}
	for {
		if id >= maxMemoryID {
			return 0, fmt.Errorf("palace: no memory identity is available")
		}
		if memory, ok := engine.Memories[id]; !ok || memory == nil {
			engine.NextID = id + 1
			return id, nil
		}
		id++
	}
}

func deleteMemoryCandidate(engine *snapshotData, id int64) (Memory, error) {
	current := engine.Memories[id]
	if current == nil {
		return Memory{}, memoryNotFound("", id)
	}
	deleted := detached(*current)
	incident := countIncidentGraphRowsBoth(engine, id)
	var next uint64
	if incident > 0 {
		var err error
		next, err = nextGraphRevision(engine)
		if err != nil {
			return Memory{}, err
		}
	}
	deleteMemoryEdges(engine, id)
	if incident > 0 {
		engine.GraphRevision = next
	}
	delete(engine.Memories, id)
	return deleted, nil
}

func (s *Store) memoryReceiptWire(in memoryMutationReceipt) seam.PalaceMemoryReceipt {
	return seam.PalaceMemoryReceipt{CommandID: in.CommandID, Database: in.Database, Action: seam.PalaceMemoryAction(in.Action),
		Memory: s.memoryToWire(detached(in.Memory)), SavedAt: in.SavedAt, ReplacedUpdatedAt: in.ReplacedUpdatedAt, WrittenBy: s.writtenBy(in.Writer)}
}

var _ seam.PalaceMemoryService = (*Store)(nil)
