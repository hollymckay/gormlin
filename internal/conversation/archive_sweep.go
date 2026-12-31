package conversation

import (
	"context"
	"errors"
	"fmt"
	"os"
	"sort"
	"strings"
	"time"

	"github.com/jeffpierce/gormlin/internal/seam"
)

// ArchiveCandidates lists the active conversations whose transcript was last appended to before idleBefore
// (every one when idleBefore is the zero time), oldest first, each with the reasons it must not be archived.
// It reads the transcript folder listing and the saved transcript summaries; no transcript is parsed beyond
// making a summary that is missing. One conversation that cannot be checked comes back with CheckErr set and
// does not stop the rest of the list.
func (s *Store) ArchiveCandidates(ctx context.Context, idleBefore time.Time) ([]ArchiveCandidate, error) {
	files, err := s.archiveFiles()
	if err != nil {
		return nil, err
	}
	listed, err := files.listTranscripts(ctx)
	if err != nil {
		return nil, err
	}
	var idle []ArchiveCandidate
	for _, t := range listed {
		if t.info == nil || (!idleBefore.IsZero() && !t.info.ModTime().Before(idleBefore)) {
			continue
		}
		idle = append(idle, ArchiveCandidate{ConversationID: seam.OpaqueID(t.id), LastAppend: t.info.ModTime(), Bytes: t.info.Size()})
	}
	if len(idle) == 0 {
		return nil, nil
	}
	open, err := openConversations()
	if err != nil {
		return nil, fmt.Errorf("read open tabs: %w", err)
	}
	work, err := s.unfinishedWork()
	if err != nil {
		return nil, err
	}
	summaries, err := files.summaries(ctx)
	if err != nil {
		return nil, err
	}
	byID := make(map[string]*transcriptSummary, len(summaries))
	for _, entry := range summaries {
		byID[entry.id] = entry.sum
	}
	for i := range idle {
		checked, checkErr := s.archiveCandidate(ctx, idle[i], byID[string(idle[i].ConversationID)], open, work)
		if checkErr != nil {
			idle[i].CheckErr = fmt.Errorf("check conversation %s: %w", idle[i].ConversationID, checkErr)
			continue
		}
		idle[i] = checked
	}
	sort.SliceStable(idle, func(i, j int) bool { return idle[i].LastAppend.Before(idle[j].LastAppend) })
	return idle, nil
}

// sweepLook is what one check of a conversation reads from disk: the transcript's size and time, the jobs that
// have not finished, and the transcript's summary (made from the transcript when missing). It is read with no
// conversation lock held, so the check made under the locks (busyFrom) touches memory only.
type sweepLook struct {
	info os.FileInfo
	work unfinishedWork
	sum  *transcriptSummary
}

func (s *Store) sweepLook(ctx context.Context, files *TranscriptFiles, id seam.OpaqueID) (sweepLook, error) {
	info, err := statTranscript(filepathOf(files, id))
	if err != nil {
		return sweepLook{}, fmt.Errorf("read transcript of conversation %s: %w", id, err)
	}
	work, err := s.unfinishedWork()
	if err != nil {
		return sweepLook{}, err
	}
	sum, err := files.summaryOf(ctx, string(id), info)
	if err != nil {
		return sweepLook{}, fmt.Errorf("read the summary of conversation %s: %w", id, err)
	}
	return sweepLook{info: info, work: work, sum: sum}, nil
}

// busyFrom is every reason the conversation may not be archived right now, by the same checks ArchiveCandidates
// makes plus the idle cutoff: what is open in a tab, queued, running or routed is read from memory here, and the
// rest from look. A transcript appended to after look is caught where the compressed copy is put in place
// (errTranscriptChanged), which compares the file with the one that was compressed.
func (s *Store) busyFrom(ctx context.Context, look sweepLook, id seam.OpaqueID, idleBefore time.Time) ([]string, error) {
	c := ArchiveCandidate{ConversationID: id, LastAppend: look.info.ModTime(), Bytes: look.info.Size()}
	c.AppendedRecently = !idleBefore.IsZero() && !look.info.ModTime().Before(idleBefore)
	open, err := openConversations()
	if err != nil {
		return nil, fmt.Errorf("read open tabs: %w", err)
	}
	if c, err = s.archiveCandidate(ctx, c, look.sum, open, look.work); err != nil {
		return nil, err
	}
	return c.BusyReasons(), nil
}

// sweepBusyReasons is look plus busyFrom: every reason the conversation may not be archived right now.
func (s *Store) sweepBusyReasons(ctx context.Context, files *TranscriptFiles, id seam.OpaqueID, idleBefore time.Time) ([]string, error) {
	look, err := s.sweepLook(ctx, files, id)
	if err != nil {
		return nil, err
	}
	return s.busyFrom(ctx, look, id, idleBefore)
}

func (s *Store) logSweepSkip(id seam.OpaqueID, title string, reasons []string, when string) {
	s.log.Info("conversation: archive by the storage sweep skipped", "module", "conversation", "conversation_id", id, "by", StorageSweepActor,
		"decision", "skip_in_use", "cause", strings.Join(reasons, ","), "checked", when, "title", title)
}

// ArchiveForStorageSweep archives one conversation for the storage sweep, never waiting: a conversation that
// is in use, or was appended to after idleBefore, is refused with *ArchiveBusyError and left alone.
//
// The busy checks run twice. First with no lock held, which also makes the summary and the compressed copy
// (the slow part, gzip of the whole transcript, never runs under the global conversation action lock).
// Then again under hub.action, the conversation's choice shard and its lineage lease, immediately before the
// compressed copy is renamed into place: that last look covers tabs, queued and saved inbox entries, a worker,
// a goal, a run, a hold and the last append, and a transcript that changed since it was compressed is refused
// too. A tab opened in the instants between that look and the rename is the same race the operator's own
// archive has; archiving is reversible and loses nothing.
//
// hub.action is never waited for and never held across reading or parsing: the disk reads the last look needs
// (listing the unfinished jobs, the summary) are made just before the lock is tried, so under it only memory is
// read and then the compressed copy is renamed in. A sweep that finds hub.action taken (a person's archive, a
// rollover, a route change) leaves the conversation for the next pass (reason catalog_action_busy) instead of
// queueing behind it.
func (s *Store) ArchiveForStorageSweep(ctx context.Context, id seam.OpaqueID, idleBefore time.Time) (StorageArchiveResult, error) {
	cmd := seam.ConversationArchiveCommand{ConversationID: id, By: StorageSweepActor}
	files, err := s.archiveFiles()
	if err != nil {
		return StorageArchiveResult{}, err
	}
	facts, archived, err := s.archiveTarget(ctx, files, id)
	if err != nil {
		return StorageArchiveResult{}, err
	}
	if archived {
		return StorageArchiveResult{}, nil
	}
	reasons, err := s.sweepBusyReasons(ctx, files, id, idleBefore)
	if err != nil {
		return StorageArchiveResult{}, err
	}
	if len(reasons) > 0 {
		s.logSweepSkip(id, facts.Title, reasons, "before_compression")
		return StorageArchiveResult{}, &ArchiveBusyError{ConversationID: id, Reasons: reasons}
	}
	lineage, err := s.archiveWorkLineage(ctx, id)
	if err != nil {
		return StorageArchiveResult{}, err
	}
	pre, err := files.precompress(string(id))
	if errors.Is(err, errTranscriptChanged) {
		s.logSweepSkip(id, facts.Title, []string{"appended_recently"}, "during_compression")
		return StorageArchiveResult{}, &ArchiveBusyError{ConversationID: id, Reasons: []string{"appended_recently"}}
	}
	if err != nil {
		return StorageArchiveResult{}, err
	}
	defer pre.discard()
	if err = archiveStepFails("precompressed"); err != nil { // tests only: the moment between the compression and the locks
		return StorageArchiveResult{}, err
	}
	look, err := s.sweepLook(ctx, files, id) // every disk read of the last check, before hub.action is tried
	if err != nil {
		return StorageArchiveResult{}, err
	}
	if !sameTranscript(pre.src, look.info) { // appended to since it was compressed; the copy would be stale
		s.logSweepSkip(id, facts.Title, []string{"appended_recently"}, "after_compression")
		return StorageArchiveResult{}, &ArchiveBusyError{ConversationID: id, Reasons: []string{"appended_recently"}}
	}
	rep := seam.ConversationArchiveReply{ConversationID: id, Action: "archive", Title: facts.Title, Kind: s.conversationKind(ctx, facts)}
	plan := &archivePlan{pre: pre, tryLock: true, rep: &rep, lastActivity: facts.archiveActivity(), recheck: func(*TranscriptFiles) error {
		late, checkErr := s.busyFrom(ctx, look, id, idleBefore)
		if checkErr != nil {
			return checkErr
		}
		if len(late) > 0 {
			return &ArchiveBusyError{ConversationID: id, Reasons: late}
		}
		return nil
	}}
	var sizes archiveSizes
	if _, err = s.archiveQuietPlanned(ctx, cmd, lineage, &sizes, plan); err != nil {
		var busy *ArchiveBusyError
		switch {
		case errors.As(err, &busy):
			s.logSweepSkip(id, facts.Title, busy.Reasons, "under_the_archive_locks")
			return StorageArchiveResult{}, busy
		case errors.Is(err, errTranscriptChanged):
			s.logSweepSkip(id, facts.Title, []string{"appended_recently"}, "under_the_archive_locks")
			return StorageArchiveResult{}, &ArchiveBusyError{ConversationID: id, Reasons: []string{"appended_recently"}}
		case errors.Is(err, errLineageStillWriting):
			return StorageArchiveResult{}, &ArchiveBusyError{ConversationID: id, Reasons: []string{"running"}}
		}
		return StorageArchiveResult{}, err
	}
	return StorageArchiveResult{OriginalBytes: sizes.original, CompressedBytes: sizes.compressed}, nil
}

func filepathOf(files *TranscriptFiles, id seam.OpaqueID) string {
	path, _, _ := files.path(string(id))
	return path
}
