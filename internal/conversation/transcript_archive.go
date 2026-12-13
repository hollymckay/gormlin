package conversation

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"
)

// archiveFolder is transcripts/archive/, with one folder per month in it (transcript_archive_months.go).
// ConversationIDs of the active folder skips folders, so a transcript moved here leaves the catalog without any
// other bookkeeping.
const archiveFolder = "archive"

func (f *TranscriptFiles) archiveRoot() string { return filepath.Join(f.root, archiveFolder) }

// archivePath is the plain path of conversationID's archived transcript where it lies: its month folder, or the
// flat archive folder when it was archived before months (and for a conversation that is not archived at all).
func (f *TranscriptFiles) archivePath(conversationID string) (string, error) {
	if _, _, err := f.path(conversationID); err != nil {
		return "", err
	}
	return filepath.Join(archiveDirOf(f.archiveRoot(), conversationID), transcriptFileName(conversationID)), nil
}

// archiveView is a read-only view of transcripts/archive/ and its month folders, built on demand.
func (f *TranscriptFiles) archiveView() (*TranscriptFiles, error) {
	if err := os.MkdirAll(f.archiveRoot(), 0o700); err != nil {
		return nil, fmt.Errorf("create transcript archive folder: %w", err)
	}
	placementRoot := f.root
	if f.placementRoot != "" {
		placementRoot = f.placementRoot
	}
	return &TranscriptFiles{root: f.archiveRoot(), placementRoot: placementRoot, open: map[string]*transcriptFileState{},
		quiet: true, sharedBoot: f.bootState()}, nil
}

// archiveSizes is what archiving one transcript stored: its bytes as they were and as stored.
type archiveSizes struct{ original, compressed int64 }

// moveToArchive stores the active transcript compressed in transcripts/archive/ and drops its in-process
// copy under the transcript lock. The steps are: compress to a temporary name and sync it, rename it to
// gen-<hex>.jsonl.gz, then remove the active file. A crash before the rename leaves the active transcript
// alone; a crash after it leaves both, the active one being the conversation's (listings and scans skip
// the compressed duplicate) and a repeat of the archive replaces the duplicate and finishes.
func (f *TranscriptFiles) moveToArchive(conversationID string) error {
	_, err := f.moveToArchiveSized(conversationID)
	return err
}

// moveToArchiveSized is moveToArchive that also says how many bytes the transcript was and was stored as. With no
// last activity given, the month is when the transcript is archived.
func (f *TranscriptFiles) moveToArchiveSized(conversationID string) (archiveSizes, error) {
	return f.moveToArchiveWith(conversationID, nil, time.Time{})
}

// moveToArchiveWith is moveToArchiveSized with the compressed copy already made outside every lock
// (precompress): under the locks it checks the transcript is still the file that was compressed and renames
// the copy into place, so the compression itself never runs while the conversation locks are held. With
// pre nil it compresses here, as an operator's archive always has. The transcript goes into the month folder of
// lastActivity (the conversation's last turn; the archive time when zero).
func (f *TranscriptFiles) moveToArchiveWith(conversationID string, pre *precompressed, lastActivity time.Time) (archiveSizes, error) {
	defer f.lockCommit(conversationID, "archive")()
	from, _, err := f.path(conversationID)
	if err != nil {
		return archiveSizes{}, err
	}
	defer f.lockConv(conversationID, "archive")()
	existing, err := f.archivePath(conversationID)
	if err != nil {
		return archiveSizes{}, err
	}
	activeArchive, oldGzip, err := archivedForms(existing)
	if err != nil {
		return archiveSizes{}, err
	}
	if activeArchive {
		return archiveSizes{}, fmt.Errorf("an archived transcript for conversation %s already exists", conversationID)
	}
	hot, err := os.Stat(from)
	if err != nil {
		return archiveSizes{}, fmt.Errorf("archive transcript of conversation %s: %w", conversationID, err)
	}
	month := archiveMonthFor(lastActivity, time.Now())
	monthDir := archiveMonthPath(f.archiveRoot(), month)
	if err := os.MkdirAll(monthDir, 0o700); err != nil {
		return archiveSizes{}, fmt.Errorf("create transcript archive folder: %w", err)
	}
	to := filepath.Join(monthDir, transcriptFileName(conversationID))
	gzTo := to + gzSuffix
	removeStaleTemps(filepath.Join(f.archiveRoot(), filepath.Base(gzTo)), archiveTempKeep)
	var read, written int64
	if pre != nil {
		if read, written, err = pre.place(hot, gzTo); err != nil {
			return archiveSizes{}, fmt.Errorf("archive transcript of conversation %s: %w", conversationID, err)
		}
	} else {
		removeStaleTemps(gzTo, 0)
		read, written, err = copyThroughTemp(from, gzTo, gzipTransform)
		if err != nil {
			return archiveSizes{}, fmt.Errorf("compress transcript of conversation %s: %w", conversationID, err)
		}
		if read != hot.Size() {
			return archiveSizes{}, fmt.Errorf("compress transcript of conversation %s: read %d bytes of %d; the active transcript is left as it is", conversationID, read, hot.Size())
		}
	}
	if oldGzip && existing != to {
		if err := os.Remove(existing + gzSuffix); err != nil && !errors.Is(err, os.ErrNotExist) {
			return archiveSizes{}, fmt.Errorf("remove older archive copy of conversation %s: %w", conversationID, err)
		}
		dropTranscriptSummary(f.archiveRoot(), conversationID)
	}
	noteArchivedMonth(f.archiveRoot(), conversationID, month) // the compressed copy is in its month folder now
	if err := archiveStepFails("compressed_copy_in_place"); err != nil {
		return archiveSizes{}, err
	}
	if err := os.Remove(from); err != nil {
		return archiveSizes{}, fmt.Errorf("archive transcript of conversation %s: compressed copy is in place but the active file could not be removed (a repeat finishes it): %w", conversationID, err)
	}
	f.moveSummary(conversationID, f.root, f.archiveRoot())
	if gz, statErr := os.Stat(gzTo); statErr == nil {
		retargetSummary(f.archiveRoot(), conversationID, hot, gz)
	}
	f.notePlacementChange()
	f.dropOpen(conversationID)
	return archiveSizes{original: read, compressed: written}, nil
}

// moveFromArchive puts an archived transcript back among the active ones: a compressed one is expanded
// to a temporary name, synced and renamed to its active name, then the compressed file is removed, so
// the restored transcript is byte for byte what was archived. A crash between the last two steps leaves
// both; the active one is the conversation's and UnarchiveConversation removes the compressed leftover.
// An archive made before compression is renamed back as it is.
func (f *TranscriptFiles) moveFromArchive(conversationID string) error {
	defer f.lockCommit(conversationID, "unarchive")()
	to, _, err := f.path(conversationID)
	if err != nil {
		return err
	}
	from, err := f.archivePath(conversationID)
	if err != nil {
		return err
	}
	defer f.lockConv(conversationID, "unarchive")()
	if _, statErr := os.Stat(to); statErr == nil {
		return fmt.Errorf("an active transcript for conversation %s already exists", conversationID)
	}
	if err := refuseSplitArchive(f.archiveRoot(), conversationID, false); err != nil {
		return err
	}
	plain, gz, err := archivedForms(from)
	if err != nil {
		return fmt.Errorf("unarchive transcript of conversation %s: %w", conversationID, err)
	}
	var gzInfo os.FileInfo
	switch {
	case plain:
		if err := os.Rename(from, to); err != nil {
			return fmt.Errorf("unarchive transcript of conversation %s: %w", conversationID, err)
		}
	case gz:
		gzInfo, _ = os.Stat(from + gzSuffix)
		removeStaleTemps(to, 0)
		if _, _, err := copyThroughTemp(from+gzSuffix, to, gunzipTransform); err != nil {
			return fmt.Errorf("expand transcript of conversation %s: %w", conversationID, err)
		}
		if err := archiveStepFails("expanded_copy_in_place"); err != nil {
			return err
		}
		if err := os.Remove(from + gzSuffix); err != nil {
			return fmt.Errorf("unarchive transcript of conversation %s: the transcript is restored but its compressed archive copy could not be removed (opening the conversation again removes it): %w", conversationID, err)
		}
	default:
		return fmt.Errorf("unarchive transcript of conversation %s: no archived transcript file: %w", conversationID, os.ErrNotExist)
	}
	f.dropExpanded(conversationID)
	f.moveSummary(conversationID, f.archiveRoot(), f.root)
	forgetArchivedMonth(f.archiveRoot(), conversationID)
	if gzInfo != nil {
		if restored, statErr := os.Stat(to); statErr == nil {
			retargetSummary(f.root, conversationID, gzInfo, restored)
		}
	}
	f.notePlacementChange()
	f.dropOpen(conversationID)
	return nil
}

// dropArchivedDuplicate removes the compressed archive copy of a conversation whose active transcript
// exists: what an interrupted unarchive leaves. It reports whether one was removed. The active transcript
// is the newer, so the compressed copy is never the one to keep.
func (f *TranscriptFiles) dropArchivedDuplicate(conversationID string) (bool, error) {
	defer f.lockCommit(conversationID, "archive_duplicate")()
	active, _, err := f.path(conversationID)
	if err != nil {
		return false, err
	}
	archived, err := f.archivePath(conversationID)
	if err != nil {
		return false, err
	}
	defer f.lockConv(conversationID, "archive_duplicate")()
	if _, err = os.Stat(active); err != nil {
		return false, nil
	}
	if err = os.Remove(archived + gzSuffix); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return false, nil
		}
		return false, err
	}
	dropTranscriptSummary(f.archiveRoot(), conversationID)
	f.dropExpanded(conversationID)
	forgetArchivedMonth(f.archiveRoot(), conversationID)
	f.notePlacementChange()
	return true, nil
}

// removeTranscript deletes the conversation's file, active or archived (plain or
// compressed, and a duplicate an interrupted archive left), and reports whether
// it was only archived. A conversation with no file is an error.
func (f *TranscriptFiles) removeTranscript(conversationID string) (archived bool, err error) {
	return f.removeTranscriptFiles(conversationID, false)
}

func (f *TranscriptFiles) removeTranscriptFiles(conversationID string, archivedOnly bool) (archived bool, err error) {
	defer f.lockCommit(conversationID, "delete")()
	active, _, err := f.path(conversationID)
	if err != nil {
		return false, err
	}
	archive, err := f.archivePath(conversationID)
	if err != nil {
		return false, err
	}
	defer f.lockConv(conversationID, "delete")()
	if err := refuseSplitArchive(f.archiveRoot(), conversationID, archivedOnly); err != nil {
		return false, err
	}
	if archivedOnly {
		if _, statErr := os.Stat(active); statErr == nil {
			return false, archiveConversationKept("The conversation is no longer archived in this month.")
		} else if !errors.Is(statErr, os.ErrNotExist) {
			return false, statErr
		}
	}
	var removedActive, removedArchive bool
	for _, candidate := range []struct {
		path     string
		archived bool
	}{{active, false}, {archive, true}, {archive + gzSuffix, true}} {
		if archivedOnly && !candidate.archived {
			continue
		}
		rmErr := os.Remove(candidate.path)
		if errors.Is(rmErr, os.ErrNotExist) {
			continue
		}
		if rmErr != nil {
			return false, fmt.Errorf("delete transcript of conversation %s: %w", conversationID, rmErr)
		}
		if candidate.archived {
			removedArchive = true
			dropTranscriptSummary(f.archiveRoot(), conversationID)
			f.dropExpanded(conversationID)
		} else {
			removedActive = true
			dropTranscriptSummary(f.root, conversationID)
		}
	}
	if !removedActive && !removedArchive {
		return false, &NotFoundError{ConversationID: conversationID}
	}
	if removedArchive {
		forgetArchivedMonth(f.archiveRoot(), conversationID)
	}
	workCommandIndexFor(f).forget(conversationID) // the file is gone, so none of its lines is evidence now
	f.notePlacementChange()
	f.dropOpen(conversationID)
	return removedArchive && !removedActive, nil
}
