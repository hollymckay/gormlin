package conversation

import (
	"context"
	"errors"
	"fmt"

	"github.com/jeffpierce/gormlin/internal/seam"
)

func (s *Store) archiveFiles() (*TranscriptFiles, error) { return settledFiles(s.transcriptFiles) }

// conversationKind says what an operator would call the conversation.
func (s *Store) conversationKind(ctx context.Context, f conversationFacts) string {
	if spawned, err := s.spawnedChildConversation(ctx, f.ConversationID); err != nil {
		childLog(s).Warn("conversation.child.archive_kind_unavailable", "module", "conversation", "conversation_id", f.ConversationID, "cause", err.Error())
	} else if spawned {
		return "child"
	}
	if f.Parent != nil {
		return "branch"
	}
	return "conversation"
}

// archiveTarget reads the conversation's facts from the active folder, or from
// the archive when it is not active. A conversation in neither is missing.
func (s *Store) archiveTarget(ctx context.Context, files *TranscriptFiles, id seam.OpaqueID) (conversationFacts, bool, error) {
	facts, err := conversationFactsFrom(ctx, files, id)
	if err == nil {
		return facts, false, nil
	}
	defer files.lockCommit(string(id), "archive_target")()
	view, viewErr := files.archiveView()
	if viewErr != nil {
		return facts, false, viewErr
	}
	archived, archivedErr := conversationFactsFrom(ctx, view, id)
	if archivedErr == nil {
		return archived, true, nil
	}
	if !isConversationMissing(archivedErr) {
		return facts, false, archivedErr
	}
	return facts, false, err
}

// requireArchiveTarget answers a conversation in neither folder as missing
// before any wait begins.
func (s *Store) requireArchiveTarget(ctx context.Context, id seam.OpaqueID) (conversationFacts, error) {
	files, err := s.archiveFiles()
	if err != nil {
		return conversationFacts{}, err
	}
	facts, _, err := s.archiveTarget(ctx, files, id)
	return facts, err
}

// beginArchiveAction starts an archive or delete: a missing conversation is
// answered as missing, an agent's request about the conversation its own reply
// is writing into applies after that reply, and anything else waits for what is
// writing into the conversation and then applies.
func (s *Store) beginArchiveAction(ctx context.Context, cmd seam.ConversationArchiveCommand, action seam.ArchiveAction,
	apply func(context.Context, seam.ConversationArchiveCommand) (seam.ConversationArchiveReply, error)) (seam.ConversationArchiveReply, error) {
	facts, err := s.requireArchiveTarget(ctx, cmd.ConversationID)
	if err != nil {
		return s.refuseArchive(string(action), cmd, err)
	}
	own, err := s.actingTurnWrites(ctx, cmd)
	if err != nil {
		return s.refuseArchive(string(action), cmd, err)
	}
	if own {
		return s.applyAfterOwnTurn(ctx, cmd, action, facts, apply), nil
	}
	return apply(ctx, cmd)
}

func (s *Store) logArchive(past string, cmd seam.ConversationArchiveCommand, rep seam.ConversationArchiveReply, extra ...any) {
	s.log.Info("conversation: "+past, append([]any{"module", "conversation", "receipt", true, "conversation_id", cmd.ConversationID,
		"kind", rep.Kind, "by", cmd.By, "catalog_revision", hub.catalogRevision()}, extra...)...)
}

func (s *Store) refuseArchive(action string, cmd seam.ConversationArchiveCommand, err error) (seam.ConversationArchiveReply, error) {
	// The refusal is returned to the caller, who shows it; it is not a host fault.
	s.log.Info("conversation: "+action+" refused", "module", "conversation", "receipt", true, "conversation_id", cmd.ConversationID,
		"by", cmd.By, "cause", err.Error())
	return seam.ConversationArchiveReply{}, err
}

// ArchiveConversation moves the transcript into transcripts/archive/ and drops
// the conversation from every in-process index at once. While a reply, a
// message delivery, a rollover or the conversation's own creation is writing
// into it, the archive waits for that and then applies. Messages waiting in its
// queue stay in the inbox queue log, held for review. Work the conversation started that is still out
// (jobs, Jobs runs, child results) keeps its results for it: they are held
// while it is archived and delivered when it comes back. An agent whose Main
// it is gets a new Main.
func (s *Store) ArchiveConversation(ctx context.Context, cmd seam.ConversationArchiveCommand) (seam.ConversationArchiveReply, error) {
	return s.beginArchiveAction(ctx, cmd, seam.ArchiveActionArchive, s.archiveWhenQuiet)
}

func (s *Store) archiveWhenQuiet(ctx context.Context, cmd seam.ConversationArchiveCommand) (seam.ConversationArchiveReply, error) {
	for {
		lineage, err := s.waitForQuietLineage(ctx, cmd.ConversationID, "archive")
		if err != nil {
			return s.refuseArchive("archive", cmd, err)
		}
		rep, err := s.archiveQuiet(ctx, cmd, lineage)
		if !errors.Is(err, errLineageStillWriting) {
			return rep, err
		}
	}
}

func (s *Store) archiveQuiet(ctx context.Context, cmd seam.ConversationArchiveCommand, lineage []seam.OpaqueID) (seam.ConversationArchiveReply, error) {
	var sizes archiveSizes
	return s.archiveQuietSized(ctx, cmd, lineage, &sizes)
}

// UnarchiveConversation moves the transcript back; the catalog lists it again,
// work held for it resumes, and the messages it had queued are in its queue
// for review (archive held them; conversation_archive_memory.go). One that is
// already active is answered as unarchived; an inbox queue log that cannot be
// read refuses it.
func (s *Store) UnarchiveConversation(ctx context.Context, cmd seam.ConversationArchiveCommand) (seam.ConversationArchiveReply, error) {
	// The catalog push goes out after hub.action is released (deferred calls run last-in first).
	ctx, flushNotifications := stateNotificationScope(ctx)
	defer flushNotifications()
	hub.action.Lock()
	defer hub.action.Unlock()
	files, err := s.archiveFiles()
	if err != nil {
		return s.refuseArchive("unarchive", cmd, err)
	}
	facts, archived, err := s.archiveTarget(ctx, files, cmd.ConversationID)
	if err != nil {
		return s.refuseArchive("unarchive", cmd, err)
	}
	rep := seam.ConversationArchiveReply{ConversationID: cmd.ConversationID, Action: "unarchive", Title: facts.Title, Kind: s.conversationKind(ctx, facts)}
	if !archived {
		removed, dupErr := files.dropArchivedDuplicate(string(cmd.ConversationID))
		if dupErr != nil {
			s.log.Warn("conversation: compressed archive copy of an active conversation not removed", "module", "conversation", "conversation_id", cmd.ConversationID,
				"cause", dupErr.Error(), "effect", "the leftover is skipped by every listing and removed by the next unarchive")
		}
		s.logArchive("unarchive applied", cmd, rep, "decision", "already_active", "cause", "transcript_in_active_folder", "stale_archive_copy_removed", removed)
		return rep, nil
	}
	// Its held messages come back for review, not for delivery: put the queue
	// log back while it is still archived (once per process), so the restore
	// holds them. A log that cannot be read refuses the unarchive: moved back
	// first, the restore that reads the log later finds the conversation
	// listed and sends a message an archive before the boot restore left there.
	if err := s.RestoreDurableInbox(ctx); err != nil {
		s.log.Warn("conversation.inbox.unarchive_restore_failed", "module", "conversation", "conversation_id", cmd.ConversationID,
			"cause", err.Error(), "effect", "the unarchive is refused and the conversation stays archived until the inbox queue log can be read")
		return s.refuseArchive("unarchive", cmd, fmt.Errorf("the conversation stays archived: its saved queued messages could not be read to keep them held for review (%w)", err))
	}
	// Match archive/delete placement ordering: the action lock is acquired
	// first, then the exact conversation's lifecycle lease. Release the lease
	// as soon as the move completes, before publishing the catalog change.
	lease, err := s.homes.ConversationLifecycle().Acquire(ctx, string(cmd.ConversationID))
	if err != nil {
		return s.refuseArchive("unarchive", cmd, err)
	}
	err = func() error {
		defer lease.Release()
		return files.moveFromArchive(string(cmd.ConversationID))
	}()
	if err != nil {
		return s.refuseArchive("unarchive", cmd, err)
	}
	hub.bumpCatalog(ctx)
	s.logArchive("unarchived", cmd, rep)
	signalWork(WorkChangeUnarchive)
	return rep, nil
}

// DeleteConversation removes the transcript file whether active or archived.
// It waits for anything writing into the conversation the way archive does,
// then applies; an agent whose Main it is gets a new Main.
func (s *Store) DeleteConversation(ctx context.Context, cmd seam.ConversationArchiveCommand) (seam.ConversationArchiveReply, error) {
	if cmd.ArchiveMonth != "" {
		rep, err := s.deleteQuiet(ctx, cmd, []seam.OpaqueID{cmd.ConversationID})
		if errors.Is(err, errLineageStillWriting) {
			rep, err = s.deleteWhenQuiet(ctx, cmd)
		}
		if isConversationMissing(err) {
			return rep, seam.TypedError{Code: seam.CodeArchiveItemGone, CauseType: seam.RefusalTargetNotFound, Message: "The archived conversation is already gone."}
		}
		return rep, err
	}
	return s.beginArchiveAction(ctx, cmd, seam.ArchiveActionDelete, s.deleteWhenQuiet)
}

func archiveConversationKept(message string) error {
	return seam.TypedError{Code: seam.CodeArchiveDeleteKept, CauseType: seam.RefusalBusy, Message: message}
}

func (s *Store) deleteWhenQuiet(ctx context.Context, cmd seam.ConversationArchiveCommand) (seam.ConversationArchiveReply, error) {
	for {
		lineage, err := s.waitForQuietLineage(ctx, cmd.ConversationID, "delete")
		if err != nil {
			return s.refuseArchive("delete", cmd, err)
		}
		rep, err := s.deleteQuiet(ctx, cmd, lineage)
		if !errors.Is(err, errLineageStillWriting) {
			return rep, err
		}
	}
}

func (s *Store) deleteQuiet(ctx context.Context, cmd seam.ConversationArchiveCommand, lineage []seam.OpaqueID) (seam.ConversationArchiveReply, error) {
	// The catalog push goes out after hub.action is released (deferred calls run last-in first).
	ctx, flushNotifications := stateNotificationScope(ctx)
	defer flushNotifications()
	defer s.returnDAGNotices(ctx) // after hub.action is released and the agent has its new Main
	hub.action.Lock()
	defer hub.action.Unlock()
	// The inbox queue log's items go back in memory first (once per process,
	// before any conversation lock, as unarchive does), so the delete settles
	// them with the rest; a log that cannot be read yet is settled by the
	// restore that reads it, which finds no transcript for them.
	if restoreErr := s.RestoreDurableInbox(ctx); restoreErr != nil {
		s.log.Info("conversation.inbox.delete_before_restore", "module", "conversation", "conversation_id", cmd.ConversationID, "cause", restoreErr.Error(),
			"effect", "its saved queued messages are settled as conversation_deleted when the inbox queue log is next put back")
	}
	files, err := s.archiveFiles()
	if err != nil {
		return s.refuseArchive("delete", cmd, err)
	}
	facts, archived, err := s.archiveTarget(ctx, files, cmd.ConversationID)
	if err != nil {
		return s.refuseArchive("delete", cmd, err)
	}
	if cmd.ArchiveMonth != "" {
		if !archived || files.archiveListMonth(string(cmd.ConversationID), facts) != cmd.ArchiveMonth {
			return s.refuseArchive("delete", cmd, archiveConversationKept("The conversation is no longer archived in this month."))
		}
	}
	rep := seam.ConversationArchiveReply{ConversationID: cmd.ConversationID, Action: "delete", Title: facts.Title, Kind: s.conversationKind(ctx, facts)}
	release, err := acquireChoiceTransaction(ctx, cmd.ConversationID)
	if err != nil {
		return s.refuseArchive("delete", cmd, err)
	}
	defer release()
	releaseLease, err := s.lockArchiveLineage(ctx, cmd.ConversationID, lineage, "delete")
	if errors.Is(err, errLineageStillWriting) {
		return rep, err
	}
	if err != nil {
		return s.refuseArchive("delete", cmd, err)
	}
	defer releaseLease()
	if err = s.refuseRetainedChildSourceDeletion(ctx, cmd.ConversationID); err != nil {
		var refusal seam.TypedError
		if cmd.ArchiveMonth != "" && errors.As(err, &refusal) && refusal.Code == seam.CodeConversationBusy {
			err = archiveConversationKept(refusal.Message)
		}
		return s.refuseArchive("delete", cmd, err)
	}
	if _, err = files.removeTranscriptFiles(string(cmd.ConversationID), cmd.ArchiveMonth != ""); err != nil {
		return s.refuseArchive("delete", cmd, err)
	}
	dropped, err := dropConversationState(cmd.ConversationID, true)
	s.conversationEnded(cmd.ConversationID)
	hub.bumpCatalog(ctx) // the deleted conversation leaves the list
	moved, routeErr := s.moveRoutesOff(ctx, cmd.ConversationID, "deleted")
	s.logArchive("deleted", cmd, rep, "was_archived", archived, "tabs_removed", dropped.tabs, "frames_dropped", dropped.frames,
		"memory_dropped", dropped.memory, "main_moved_for", moved)
	if err != nil {
		return s.refuseArchive("delete", cmd, fmt.Errorf("deleted, but the saved tabs could not be updated: %w", err))
	}
	if routeErr != nil {
		return s.refuseArchive("delete", cmd, fmt.Errorf("deleted, but a new Main could not be started for its agent: %w", routeErr))
	}
	return rep, nil
}

// ListArchivedConversations returns the first archive page.
func (s *Store) ListArchivedConversations(ctx context.Context) (seam.ArchivedConversationList, error) {
	return s.ListArchivedConversationPage(ctx, "")
}

var _ seam.ConversationArchiveStore = (*Store)(nil)
