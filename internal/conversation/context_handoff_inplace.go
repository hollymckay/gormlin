package conversation

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/jeffpierce/gormlin/internal/seam"
)

// A controlled compaction requested from a chat (an attached conversation)
// continues in that same chat. The handoff the agent wrote becomes the chat's
// new starting context: a host checkpoint whose summary is the handoff covers
// every turn up to and including the one that wrote it, so the next request
// sends the handoff instead of that history. The conversation, its tab, its
// title, its goal and its inbox stay exactly where they are; only the model's
// context starts over (Jeff, Tue 2026-11-24: reuse the chat, update the session).
//
// factContextHandoff records that on the conversation itself, so the next
// native turn knows to start a fresh provider thread from the handoff instead
// of continuing the thread that holds the old history (readContinuation).
const factContextHandoff = "context_handoff"

type contextHandoffFact struct {
	CommandID         seam.OpaqueID `json:"command_id"`
	CheckpointID      seam.OpaqueID `json:"checkpoint_id"`
	CoveredHeadID     seam.OpaqueID `json:"covered_head_id"`
	CoveredGeneration int           `json:"covered_generation"`
	SessionMemoryRef  string        `json:"session_memory_ref"`
	HandoffMemoryRef  string        `json:"handoff_memory_ref"`
	At                time.Time     `json:"at"`
}

// noticeContextHandoff is the chat row that says the compaction finished. Without it the
// chat looked like the turn just ended with nothing changed; only the context panel knew
// (Jeff, Tue 2026-11-24 13:46 PT). It renders as a completed row after the compaction turn
// (frontend/src/shell/conversationNotices.ts).
const noticeContextHandoff = "context_handoff_compacted"

func contextHandoffNoticeMessage(view seam.ContextRollover) string {
	saved := "the saved handoff"
	if view.HandoffMemoryRef != "" {
		saved = "the handoff saved as " + view.HandoffMemoryRef
	}
	if view.SessionMemoryRef != "" {
		saved += " (session summary " + view.SessionMemoryRef + ")"
	}
	return "Context compacted. This chat continues from " + saved + "; the messages above stay here but are no longer in the model's context."
}

// handoffCheckpointTrigger names the checkpoint a controlled handoff wrote.
const handoffCheckpointTrigger = "controlled_handoff"

func handoffCheckpointID(command seam.OpaqueID) seam.OpaqueID { return "handoff-" + command }

// rolloverContinuesInPlace: a rollover requested from an attached chat
// continues in that chat. A work invocation (a DAG worker's conversation) has
// no attachment and keeps its successor conversation: its work origin follows
// the successor and its closeout result is not the work's result.
func rolloverContinuesInPlace(commandID seam.OpaqueID) bool {
	hub.mu.Lock()
	defer hub.mu.Unlock()
	record := hub.rollovers[commandID]
	return record != nil && record.start.Attachment.AttachmentID != ""
}

// commitContextRolloverInPlace saves the handoff as the chat's new starting
// context and retires the rollover intent. Nothing is created, moved or opened.
func (s *Store) commitContextRolloverInPlace(ctx context.Context, commandID seam.OpaqueID) (seam.ContextRollover, error) {
	ctx, flushNotifications := stateNotificationScope(ctx)
	defer flushNotifications()
	hub.action.Lock()
	defer hub.action.Unlock()
	hub.mu.Lock()
	record, ok := hub.rollovers[commandID]
	var view seam.ContextRollover
	var start seam.ContextRolloverStart
	preparing := false
	if ok {
		view, start, preparing = record.view, record.start, record.preparing
	}
	hub.mu.Unlock()
	if !ok {
		return seam.ContextRollover{}, catalogError(seam.CodeConversationMissing, "context_rollover_intent_missing", "The rollover intent is unavailable.")
	}
	if preparing {
		return seam.ContextRollover{}, admissionConflict("context_rollover_preparing", "The closeout is still being saved. Retry after it is resolved.")
	}
	if view.Phase != "handoff_ready" {
		return seam.ContextRollover{}, catalogError(seam.CodeConversationActionConflict, "context_rollover_handoff_missing", "Palace references and the handoff must be saved before the chat continues from them.")
	}
	conversation := view.Predecessor.ConversationID
	lease, err := s.homes.ConversationLifecycle().Acquire(ctx, string(conversation))
	if err != nil {
		return view, err
	}
	defer lease.Release()
	current, err := readCoordinate(ctx, conversation)
	if err != nil {
		return view, err
	}
	if err = rolloverHeadFence(ctx, start, current); err != nil {
		return view, retainRolloverFailure(ctx, commandID, err)
	}
	checkpoint := seam.ContextCheckpoint{ID: handoffCheckpointID(commandID), ConversationID: conversation,
		CoveredHeadID: current.HeadID, CoveredGeneration: current.Generation, SourceDigest: view.SourceDigest,
		Method: seam.ContextSummaryMethod, Trigger: handoffCheckpointTrigger, Summary: view.Bootstrap,
		SummarizedTurns: []seam.ContextSummarizedTurn{}, CreatedByOperationID: start.SourceOperationID,
		SummaryUsageAttemptIDs: []seam.OpaqueID{}, CreatedAt: view.UpdatedAt.UTC()}
	if err = s.appendHandoffCheckpoint(ctx, checkpoint, current); err != nil {
		s.log.Error("conversation.context_rollover.in_place_checkpoint_failed", "module", "conversation", "command_id", commandID,
			"conversation_id", conversation, "covered_generation", current.Generation, "cause", err.Error(),
			"effect", "the chat keeps its full context; the handoff is retried on the next recovery pass")
		return view, retainRolloverFailure(ctx, commandID, err)
	}
	files, err := settledFiles(s.transcriptFiles)
	if err != nil {
		return view, retainRolloverFailure(ctx, commandID, err)
	}
	fact := contextHandoffFact{CommandID: commandID, CheckpointID: checkpoint.ID, CoveredHeadID: current.HeadID,
		CoveredGeneration: current.Generation, SessionMemoryRef: view.SessionMemoryRef, HandoffMemoryRef: view.HandoffMemoryRef,
		At: time.Now().UTC()}
	var marked contextHandoffFact
	if found, readErr := files.ReadFact(ctx, string(conversation), factContextHandoff, &marked); readErr != nil {
		return view, retainRolloverFailure(ctx, commandID, readErr)
	} else if !found || marked.CommandID != commandID {
		if err = files.AppendFact(ctx, string(conversation), factContextHandoff, fact); err != nil {
			return view, retainRolloverFailure(ctx, commandID, err)
		}
		if err = files.carryStickyFacts(ctx, string(conversation), int64(current.Generation)); err != nil {
			s.log.Warn("conversation.context_rollover.in_place_facts_not_carried", "module", "conversation", "command_id", commandID,
				"conversation_id", conversation, "cause", err.Error(),
				"effect", "the next full read of this chat looks for its title and model choice before the handoff")
		}
	}
	// The intent is finished: drop it, so every successor lookup (inbox,
	// goals, child results, work replay) reads this chat as having none.
	hub.mu.Lock()
	delete(hub.rollovers, commandID)
	for i, id := range hub.rolloverOrder {
		if id == commandID {
			hub.rolloverOrder = append(hub.rolloverOrder[:i:i], hub.rolloverOrder[i+1:]...)
			break
		}
	}
	hub.mu.Unlock()
	// The compaction has happened either way; a notice that cannot be saved is logged, not hidden.
	noticeOutcome, noticeCause := "recorded", ""
	if _, noticeErr := s.RecordConversationNotice(ctx, seam.AttachmentCoordinate{ConversationID: conversation},
		seam.ConversationNotice{Code: noticeContextHandoff, Message: contextHandoffNoticeMessage(view), AnchorOperationID: start.SourceOperationID},
		commandID); noticeErr != nil {
		noticeOutcome, noticeCause = "failed", noticeErr.Error()
		s.log.Warn("conversation.context_rollover.in_place_notice_failed", "module", "conversation", "receipt", true, "command_id", commandID,
			"conversation_id", conversation, "cause", noticeCause, "effect", "the chat compacted but shows no row saying so")
	}
	view.Phase, view.Cause, view.UpdatedAt = "committed", "", time.Now().UTC()
	notifyActivityContext(ctx, string(conversation))
	signalWork(WorkChangeRollover)
	s.log.Info("conversation.context_rollover.committed_in_place", "module", "conversation", "receipt", true, "command_id", commandID,
		"conversation_id", conversation, "checkpoint_id", checkpoint.ID, "covered_head_id", current.HeadID,
		"covered_generation", current.Generation, "summary_bytes", len(checkpoint.Summary),
		"session_memory_ref", view.SessionMemoryRef, "handoff_memory_ref", view.HandoffMemoryRef,
		"source_operation_id", start.SourceOperationID, "chat_notice", noticeOutcome, "chat_notice_cause", noticeCause)
	return view, nil
}

// appendHandoffCheckpoint writes the handoff checkpoint and its context floor.
func (s *Store) appendHandoffCheckpoint(ctx context.Context, checkpoint seam.ContextCheckpoint, head seam.ConversationCoordinate) error {
	if s == nil || s.homes == nil || s.homes.Files == nil {
		return fmt.Errorf("conversation: context checkpoint store is unavailable")
	}
	if err := validateContextCheckpoint(seam.ContextCheckpointTarget{}, checkpoint); err != nil {
		return err
	}
	if err := appendCheckpoint(s.homes, checkpoint); err != nil {
		return fmt.Errorf("conversation: save handoff checkpoint: %w", err)
	}
	return nil
}

// ReadHandoffRoute returns only destinations proven by a completed handoff
// in this conversation. A personal database name implies no other roles.
func (s *Store) ReadHandoffRoute(ctx context.Context, id seam.OpaqueID) (string, string, error) {
	files, err := settledFiles(s.transcriptFiles)
	if err != nil {
		return "", "", err
	}
	var fact contextHandoffFact
	found, err := files.ReadFact(ctx, string(id), factContextHandoff, &fact)
	if err == nil && !found {
		// A later summary hides the handoff. Do not carry its floor forward:
		// that would reopen generations the summary already covered.
		found, err = files.findOlderHandoff(ctx, string(id), &fact)
	}
	if err != nil || !found {
		return "", "", err
	}
	sessions, _, okS := strings.Cut(fact.SessionMemoryRef, ":")
	handoff, _, okH := strings.Cut(fact.HandoffMemoryRef, ":")
	if !okS || !okH || sessions == "" || handoff == "" {
		return "", "", fmt.Errorf("saved handoff lacks a complete Palace route")
	}
	return sessions, handoff, nil
}

// findOlderHandoff reads the last olderFloorReadBytes of the transcript. A handoff
// further back counts as none: the caller then saves to the agent's own database.
func (f *TranscriptFiles) findOlderHandoff(ctx context.Context, id string, fact *contextHandoffFact) (bool, error) {
	path, _, err := f.path(id)
	if err != nil {
		return false, err
	}
	defer f.lockConv(id, "read_handoff_route")()
	if err := ctx.Err(); err != nil {
		return false, err
	}
	info, err := os.Stat(path)
	if err != nil {
		return false, err
	}
	var raw json.RawMessage
	_, err = scanFactsBackward(path, info.Size(), olderFloorReadBytes, func(name string, value json.RawMessage) bool {
		if name != factContextHandoff {
			return ctx.Err() == nil
		}
		raw = value
		return false
	})
	if err != nil {
		return false, err
	}
	if err := ctx.Err(); err != nil {
		return false, err
	}
	if raw != nil {
		return true, json.Unmarshal(raw, fact)
	}
	return false, nil
}
