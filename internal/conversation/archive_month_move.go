package conversation

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/jeffpierce/gormlin/internal/seam"
)

// Chats archived before month folders existed lie flat in transcripts/archive/. MoveArchiveIntoMonths files each one
// into transcripts/archive/<YYYY-MM>/ (the month of its last activity, or the archive time when unknown),
// its summary into that month's summaries/ folder. It runs once per start in the background (cmd/gormlin
// archive_months.go), like the jobs mover (jobfiles archive_month_move.go).
//
// Each chat is moved under its own transcript locks (the ones archive, restore and delete take), never under the
// conversation action lock, and the mover rests between chats. A transcript moves in one rename. Where a file
// already holds the same transcript, the mover keeps it and clears the duplicate. Conflicting bytes are kept
// and reported. A start that stops halfway leaves the rest readable in the archive for the next start.

// ArchiveMonthMoveReport is what one MoveArchiveIntoMonths did.
type ArchiveMonthMoveReport struct {
	Listed, Moved, AlreadyMonthly, Gone, Failed int
	Months                                      map[string]int
	FailedSample                                []string
}

// archiveMoveRest is how long the mover rests after each chat.
const archiveMoveRest = 2 * time.Millisecond

// MoveArchiveIntoMonths files every flat archived chat into its month folder and logs one receipt. Only a failure to
// list the archive folder is returned; a chat's own failure is counted, sampled and left where it is.
func (s *Store) MoveArchiveIntoMonths(ctx context.Context) (report ArchiveMonthMoveReport, stopped error) {
	report.Months = map[string]int{}
	started := time.Now()
	defer func() { s.logArchiveMonths(report, started, stopped) }()
	files, err := s.archiveFiles()
	if err != nil {
		return report, err
	}
	root := files.archiveRoot()
	entries, err := os.ReadDir(root)
	if errors.Is(err, os.ErrNotExist) {
		return report, nil
	}
	if err != nil {
		report.recordFailure(err)
		return report, fmt.Errorf("list archived transcripts: %w", err)
	}
	for _, dir := range archiveMonthDirs(root) {
		monthly, err := os.ReadDir(dir)
		if err != nil {
			if !errors.Is(err, os.ErrNotExist) {
				report.recordFailure(err)
			}
			continue
		}
		for _, entry := range monthly {
			if plain := archivedPlainName(entry); plain != "" && !shadowedMonthlyArchive(dir, plain) && (!strings.HasSuffix(entry.Name(), gzSuffix) || !shadowedArchiveCopy(dir, plain)) {
				report.AlreadyMonthly++
			}
		}
	}
	var flatIDs []string
	seenFlat := map[string]bool{}
	for _, entry := range entries {
		plain := archivedPlainName(entry)
		raw, decodeErr := hex.DecodeString(strings.TrimSuffix(strings.TrimPrefix(plain, "gen-"), ".jsonl"))
		if plain == "" || decodeErr != nil || len(raw) == 0 || transcriptFileName(string(raw)) != plain {
			continue
		}
		id := string(raw)
		if !seenFlat[id] {
			seenFlat[id] = true
			flatIDs = append(flatIDs, id)
		}
	}
	report.Listed = len(flatIDs)
	if len(flatIDs) == 0 {
		return report, nil
	}

	// This one boot scan reads by the path it listed. Let it finish before
	// moving anything so command and operation evidence cannot slip past it.
	index := workCommandIndexFor(files)
	index.start()
	select {
	case <-ctx.Done():
		return report, ctx.Err()
	case <-index.ready:
	}
	for _, id := range flatIDs {
		if err := ctx.Err(); err != nil {
			return report, err
		}
		month, moveErr := s.fileArchivedChat(files, id)
		switch {
		case errors.Is(moveErr, os.ErrNotExist):
			report.Gone++ // restored, deleted or moved meanwhile
		case moveErr != nil:
			report.recordFailure(fmt.Errorf("conversation %s: %w", id, moveErr))
			s.log.Debug("conversation archive month move could not finish", "module", "conversation", "conversation_id", id, "cause", moveErr.Error())
		case month != "":
			report.Moved++
			report.Months[month]++
		}
		time.Sleep(archiveMoveRest)
	}
	return report, nil
}

func (r *ArchiveMonthMoveReport) recordFailure(err error) {
	r.Failed++
	if len(r.FailedSample) < 5 {
		r.FailedSample = append(r.FailedSample, err.Error())
	}
}

// fileArchivedChat moves one flat archived chat and its summary into its month folder under the chat's locks.
func (s *Store) fileArchivedChat(files *TranscriptFiles, id string) (string, error) {
	defer files.lockCommit(id, "archive_month_move")()
	defer files.lockConv(id, "archive_month_move")()
	root := files.archiveRoot()
	name := transcriptFileName(id)
	flatPlain := filepath.Join(root, name)
	plain, gz, err := archivedForms(flatPlain)
	if err != nil {
		return "", fmt.Errorf("read archive before moving: %w", err)
	}
	file := name
	if !plain {
		if !gz {
			return "", os.ErrNotExist
		}
		if _, err := os.Stat(filepath.Join(files.root, name)); err == nil {
			return "", os.ErrNotExist
		} else if !errors.Is(err, os.ErrNotExist) {
			return "", fmt.Errorf("check for active transcript before moving: %w", err)
		}
		file += gzSuffix
	}
	fileInfo, err := os.Stat(filepath.Join(root, file))
	if err != nil {
		return "", fmt.Errorf("read archive before moving: %w", err)
	}
	summaryName := strings.TrimSuffix(name, ".jsonl") + ".json"
	lastActivity := s.flatArchiveActivity(root, id, name, summaryName, fileInfo)
	month := archiveMonthFor(lastActivity, fileInfo.ModTime())
	monthDir := archiveMonthPath(root, month)
	if known := indexedArchiveDir(root, name); known != root && known != monthDir {
		if plain, gz, err := archivedForms(filepath.Join(known, name)); err != nil {
			return "", fmt.Errorf("read archive in %s: %w", filepath.Base(known), err)
		} else if plain || gz {
			monthDir, month = known, filepath.Base(known)
		}
	}
	if err := os.MkdirAll(monthDir, 0o700); err != nil {
		return "", fmt.Errorf("create %s: %w", month, err)
	}
	if plain && gz {
		// Moving two names could leave the gzip in a month and the authoritative plain file flat after a crash.
		if err := removeMatchingArchive(flatPlain+gzSuffix, flatPlain); err != nil {
			return "", fmt.Errorf("verify legacy archive pair; both kept flat: %w", err)
		}
		s.log.Info("conversation archive month move: duplicate gzip removed", "module", "conversation", "conversation_id", id, "month", month, "cause", "same_transcript_bytes")
	}
	flatFile := filepath.Join(root, file)
	monthlyFile := filepath.Join(monthDir, name)
	monthlyPlain, monthlyGz, err := archivedForms(monthlyFile)
	if err != nil {
		return "", err
	}
	moved := archiveDirOf(root, id) == root
	if monthlyPlain || monthlyGz {
		if !monthlyPlain {
			monthlyFile += gzSuffix
		}
		if err := removeMatchingArchive(flatFile, monthlyFile); err != nil {
			return "", fmt.Errorf("verify existing archive in %s; both copies kept: %w", month, err)
		}
		s.log.Info("conversation archive month move: existing month copy kept", "module", "conversation", "conversation_id", id, "month", month, "cause", "same_transcript_bytes")
	} else if err := os.Rename(flatFile, filepath.Join(monthDir, file)); err != nil {
		return "", fmt.Errorf("move %s into %s: %w", file, month, err)
	} else {
		moved = true
	}
	noteArchivedMonth(root, id, month)
	from, to := filepath.Join(root, summaryFolder, summaryName), filepath.Join(monthDir, summaryFolder, summaryName)
	if err := moveFlatArchiveSummary(from, to); err != nil && !errors.Is(err, os.ErrNotExist) {
		s.log.Debug("conversation archive month move: summary not moved with its chat", "module", "conversation", "conversation_id", id,
			"cause", err.Error(), "effect", "it is made again from the transcript the next time it is needed; the leftover is removed by the storage sweep")
	}
	files.notePlacementChange()
	if !moved {
		return "", nil // the receipt's initial census already counted the monthly transcript
	}
	return month, nil
}

// removeMatchingArchive clears a redundant file only after both transcripts have been read and verified.
func removeMatchingArchive(duplicate, keep string) error {
	dupHash, err := archiveDigest(duplicate)
	if err != nil {
		return err
	}
	keepHash, err := archiveDigest(keep)
	if err != nil {
		return err
	}
	if !bytes.Equal(dupHash, keepHash) {
		return errors.New("the transcript contents differ")
	}
	return os.Remove(duplicate)
}

func archiveDigest(path string) ([]byte, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	digest := sha256.New()
	if isGzipPath(path) {
		_, err = gunzipTransform(digest, file)
	} else {
		_, err = io.Copy(digest, file)
	}
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", filepath.Base(path), err)
	}
	return digest.Sum(nil), nil
}

func (s *Store) flatArchiveActivity(root, id, name, summaryName string, info os.FileInfo) time.Time {
	sum, _, err := readSummaryFile(filepath.Join(root, summaryFolder, summaryName))
	if err == nil && sum.describes(info) && sum.Facts != nil {
		return sum.Facts.archiveActivity()
	}
	return info.ModTime()
}

func moveFlatArchiveSummary(from, to string) error {
	if _, err := os.Stat(from); err != nil {
		return err
	}
	if _, err := os.Stat(to); err == nil {
		return fmt.Errorf("summary destination already exists: %s", filepath.Base(to))
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(to), 0o700); err != nil {
		return err
	}
	return os.Rename(from, to)
}

// logArchiveMonths is the pass's receipt.
func (s *Store) logArchiveMonths(r ArchiveMonthMoveReport, started time.Time, stopped error) {
	months := make([]string, 0, len(r.Months))
	for month, n := range r.Months {
		months = append(months, fmt.Sprintf("%s=%d", month, n))
	}
	sort.Strings(months)
	args := []any{"module", string(seam.ModuleConversation), "listed", r.Listed, "moved", r.Moved, "already_monthly", r.AlreadyMonthly, "months", months, "gone", r.Gone,
		"failed", r.Failed, "failed_sample", r.FailedSample, "elapsed_ms", time.Since(started).Milliseconds()}
	if stopped != nil {
		args = append(args, "stopped", stopped.Error(), "effect", "the rest is filed at the next start")
	}
	s.log.Info("conversation archive filed by month", args...)
}
