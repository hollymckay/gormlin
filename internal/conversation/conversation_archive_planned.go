package conversation

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jeffpierce/gormlin/internal/seam"
)

// archiveQuietSized is archiveQuiet that also says how many bytes the transcript was and was stored as.
func (s *Store) archiveQuietSized(ctx context.Context, cmd seam.ConversationArchiveCommand, lineage []seam.OpaqueID, sizes *archiveSizes) (seam.ConversationArchiveReply, error) {
	return s.archiveQuietPlanned(ctx, cmd, lineage, sizes, nil)
}

// archivePlan is what the storage sweep adds to an archive: a compressed copy made before any lock was
// taken, and a last look at whether the conversation may still be archived, made under the locks.
// tryLock says hub.action is tried, not waited for (a sweep gives way to whatever holds it); rep is the reply
// the sweep already built from the conversation's facts, so nothing is parsed under the lock to name it.
type archivePlan struct {
	pre          *precompressed
	recheck      func(files *TranscriptFiles) error
	tryLock      bool
	rep          *seam.ConversationArchiveReply
	lastActivity time.Time // the conversation's last turn: the archive's month folder (transcript_archive_months.go)
}

func (s *Store) archiveQuietPlanned(ctx context.Context, cmd seam.ConversationArchiveCommand, lineage []seam.OpaqueID, sizes *archiveSizes, plan *archivePlan) (seam.ConversationArchiveReply, error) {
	// The catalog push goes out after hub.action is released (deferred calls run last-in first).
	ctx, flushNotifications := stateNotificationScope(ctx)
	defer flushNotifications()
	defer s.returnDAGNotices(ctx) // after hub.action is released and the agent has its new Main
	if plan != nil && plan.tryLock {
		if !hub.action.TryLock() {
			s.log.Info("conversation: archive by the storage sweep skipped", "module", "conversation", "conversation_id", cmd.ConversationID, "by", cmd.By,
				"decision", "skip_in_use", "cause", "catalog_action_busy", "checked", "before_hub_action", "effect", "left in place; the next pass tries again")
			return seam.ConversationArchiveReply{}, &ArchiveBusyError{ConversationID: cmd.ConversationID, Reasons: []string{"catalog_action_busy"}}
		}
	} else {
		hub.action.Lock()
	}
	defer hub.action.Unlock()
	files, err := s.archiveFiles()
	if err != nil {
		return s.refuseArchive("archive", cmd, err)
	}
	var rep seam.ConversationArchiveReply
	var lastActivity time.Time
	if plan != nil && plan.rep != nil {
		rep, lastActivity = *plan.rep, plan.lastActivity // the sweep named the active conversation before the lock; moving it fails if it is gone
	} else {
		facts, archived, err := s.archiveTarget(ctx, files, cmd.ConversationID)
		if err != nil {
			return s.refuseArchive("archive", cmd, err)
		}
		rep = seam.ConversationArchiveReply{ConversationID: cmd.ConversationID, Action: "archive", Title: facts.Title, Kind: s.conversationKind(ctx, facts)}
		lastActivity = facts.archiveActivity()
		if archived {
			s.logArchive("archive applied", cmd, rep, "decision", "already_archived", "cause", "transcript_in_archive")
			return rep, nil
		}
	}
	release, err := acquireChoiceTransaction(ctx, cmd.ConversationID)
	if err != nil {
		return s.refuseArchive("archive", cmd, err)
	}
	defer release()
	releaseLease, err := s.lockArchiveLineage(ctx, cmd.ConversationID, lineage, "archive")
	if errors.Is(err, errLineageStillWriting) {
		return rep, err
	}
	if err != nil {
		return s.refuseArchive("archive", cmd, err)
	}
	defer releaseLease()
	var pre *precompressed
	if plan != nil {
		if err := plan.recheck(files); err != nil { // tabs, queued entries, the idle cutoff: as late as the locks allow
			return rep, err
		}
		pre = plan.pre
	}
	moved, err := files.moveToArchiveWith(string(cmd.ConversationID), pre, lastActivity)
	if err != nil {
		return s.refuseArchive("archive", cmd, err)
	}
	*sizes = moved
	dropped, err := dropConversationState(cmd.ConversationID, false)
	s.conversationEnded(cmd.ConversationID)
	hub.bumpCatalog(ctx) // the archived conversation leaves the list (550e377e; lost when S6 moved this function here)
	mainMoved, routeErr := s.moveRoutesOff(ctx, cmd.ConversationID, "archived")
	s.logArchive("archived", cmd, rep, "original_bytes", sizes.original, "compressed_bytes", sizes.compressed, "tabs_removed", dropped.tabs, "attachments_closed", dropped.attachments, "frames_dropped", dropped.frames,
		"memory_dropped", dropped.memory, "main_moved_for", mainMoved)
	if err != nil {
		return s.refuseArchive("archive", cmd, fmt.Errorf("archived, but the saved tabs could not be updated: %w", err))
	}
	if routeErr != nil {
		return s.refuseArchive("archive", cmd, fmt.Errorf("archived, but a new Main could not be started for its agent: %w", routeErr))
	}
	return rep, nil
}
