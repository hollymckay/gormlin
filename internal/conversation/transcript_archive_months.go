package conversation

import (
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/jeffpierce/gormlin/internal/jobfiles"
	"github.com/jeffpierce/gormlin/internal/seam"
)

// Archived conversations are kept by month (ruling gormlin:198): transcripts/archive/<YYYY-MM>/gen-<hex>.jsonl.gz,
// with its saved summary in transcripts/archive/<YYYY-MM>/summaries/. The month is the local calendar month of the
// conversation's last activity (its last turn, conversationFacts.UpdatedAt), the same rule and folder name the jobs
// archive uses (jobfiles.MonthOf), so a person can delete a whole month of old chats by hand and the Archived list
// groups by that month. Chats archived before months existed lie flat in transcripts/archive/ until the boot mover
// files them (archive_month_move.go); every reader looks there too.
//
// This file is the one place that names an archived transcript's folder. archiveDirs is every archive folder (for a
// listing, read fresh each time, so a month folder deleted by hand simply is not listed); archiveDirOf is the folder
// that holds one conversation (for a lookup), from an in-process index of which month holds which transcript. The
// index is read from the month folders the first time it is used and kept up to date by every archive, restore,
// delete and move this process makes, and by every listing of the archive. An entry whose file a person deleted by
// hand is a path that does not exist: the lookup finds no archived transcript, as for any conversation that is gone.

// isArchiveRoot reports whether dir is a transcripts/archive folder.
func isArchiveRoot(dir string) bool { return filepath.Base(dir) == archiveFolder }

// isArchiveMonthDir reports whether dir is a month folder of a transcripts/archive folder.
func isArchiveMonthDir(dir string) bool {
	return jobfiles.IsArchiveMonth(filepath.Base(dir)) && isArchiveRoot(filepath.Dir(dir))
}

// archiveRootOf is the transcripts/archive folder dir belongs to: dir itself, or its parent for a month folder.
func archiveRootOf(dir string) string {
	if isArchiveMonthDir(dir) {
		return filepath.Dir(dir)
	}
	return dir
}

func archiveMonthPath(root, month string) string { return filepath.Join(root, month) }

// archiveMonthDirs lists the month folders of archiveRoot, oldest first.
func archiveMonthDirs(archiveRoot string) []string {
	x := archiveIndexFor(archiveRoot)
	x.mu.Lock()
	defer x.mu.Unlock()
	return x.readMonthDirsLocked(archiveRoot)
}

// readMonthDirsLocked reconciles known months with the directory entries on disk.
func (x *transcriptArchiveIndex) readMonthDirsLocked(archiveRoot string) []string {
	entries, err := os.ReadDir(archiveRoot)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		slog.Default().Info("conversation archive months could not be listed", "module", string(seam.ModuleConversation), "cause", err.Error())
		return nil
	}
	var dirs []string
	present := make(map[string]bool)
	for _, entry := range entries {
		if entry.IsDir() && jobfiles.IsArchiveMonth(entry.Name()) {
			present[entry.Name()] = true
			dirs = append(dirs, archiveMonthPath(archiveRoot, entry.Name()))
		}
	}
	for month := range x.months {
		if !present[month] {
			x.forgetMonthLocked(month)
		}
	}
	x.months = present
	sort.Strings(dirs)
	return dirs
}

// archiveDirs is every folder of archiveRoot that holds archived transcripts: the flat one first, then each month.
func archiveDirs(archiveRoot string) []string {
	return append([]string{archiveRoot}, archiveMonthDirs(archiveRoot)...)
}

// transcriptArchiveIndex is which month folder of one archive holds each archived transcript (by plain file name).
type transcriptArchiveIndex struct {
	mu     sync.Mutex
	loaded bool
	where  map[string]string // gen-<hex>.jsonl -> YYYY-MM
	months map[string]bool
}

var transcriptArchiveIndexes sync.Map // summaryBookKey(archive root) -> *transcriptArchiveIndex

func archiveIndexFor(archiveRoot string) *transcriptArchiveIndex {
	key := summaryBookKey(archiveRoot)
	if value, ok := transcriptArchiveIndexes.Load(key); ok {
		return value.(*transcriptArchiveIndex)
	}
	value, _ := transcriptArchiveIndexes.LoadOrStore(key, &transcriptArchiveIndex{where: map[string]string{}, months: map[string]bool{}})
	return value.(*transcriptArchiveIndex)
}

// loadLocked reads every month folder's names the first time. The caller holds x.mu.
func (x *transcriptArchiveIndex) loadLocked(archiveRoot string) {
	if x.loaded {
		return
	}
	x.loaded = true
	started := time.Now()
	for _, dir := range x.readMonthDirsLocked(archiveRoot) {
		entries, err := os.ReadDir(dir)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				x.forgetMonthLocked(filepath.Base(dir))
			} else {
				slog.Default().Info("conversation archive month could not be listed", "module", string(seam.ModuleConversation), "month", filepath.Base(dir), "cause", err.Error())
			}
			continue
		}
		for _, entry := range entries {
			if plain := archivedPlainName(entry); plain != "" {
				x.where[plain] = filepath.Base(dir)
			}
		}
	}
	if len(x.where) > 0 {
		slog.Default().Debug("conversation archive months read", "module", string(seam.ModuleConversation), "transcripts", len(x.where),
			"elapsed_us", time.Since(started).Microseconds())
	}
}

func (x *transcriptArchiveIndex) forgetMonthLocked(month string) {
	if !x.months[month] {
		return
	}
	delete(x.months, month)
	for name, dir := range x.where {
		if dir == month {
			delete(x.where, name)
		}
	}
	slog.Default().Info("conversation archive month folder is gone", "module", string(seam.ModuleConversation), "month", month, "cause", "folder_missing")
}

// archivedPlainName is the plain transcript name an archive folder entry stands for ("" for anything else).
func archivedPlainName(entry os.DirEntry) string {
	name := entry.Name()
	if entry.IsDir() || !strings.HasPrefix(name, "gen-") {
		return ""
	}
	if plain := strings.TrimSuffix(name, gzSuffix); strings.HasSuffix(plain, ".jsonl") {
		return plain
	}
	return ""
}

// archiveDirOf is the folder of archiveRoot that holds conversationID's archived transcript: its month folder when
// one is known, else archiveRoot itself (the old flat place, and where a lookup of a chat never archived looks).
func archiveDirOf(archiveRoot, conversationID string) string {
	name := transcriptFileName(conversationID)
	dir := indexedArchiveDir(archiveRoot, name)
	if dir != archiveRoot {
		// An interrupted older mover could leave the plain transcript flat and its gzip in a month.
		if _, err := os.Stat(filepath.Join(archiveRoot, name)); err == nil {
			return archiveRoot
		}
	}
	return dir
}

// shadowedMonthlyArchive reports whether the authoritative plain transcript is still in the flat archive.
func shadowedMonthlyArchive(dir, name string) bool {
	root := archiveRootOf(dir)
	if root == dir {
		return false
	}
	_, err := os.Stat(filepath.Join(root, name))
	return err == nil
}

// indexedArchiveDir locates the month on disk, including a gzip shadowed by an authoritative flat plain file.
func indexedArchiveDir(archiveRoot, name string) string {
	x := archiveIndexFor(archiveRoot)
	x.mu.Lock()
	defer x.mu.Unlock()
	x.loadLocked(archiveRoot)
	month := x.where[name]
	if month == "" {
		return archiveRoot
	}
	dir := archiveMonthPath(archiveRoot, month)
	if _, err := os.Stat(dir); errors.Is(err, os.ErrNotExist) {
		x.forgetMonthLocked(month)
		return archiveRoot
	}
	return dir
}

// noteArchivedMonth records that conversationID's archived transcript is (or is going) in month.
func noteArchivedMonth(archiveRoot, conversationID, month string) {
	x := archiveIndexFor(archiveRoot)
	x.mu.Lock()
	x.loadLocked(archiveRoot)
	x.where[transcriptFileName(conversationID)] = month
	x.months[month] = true
	x.mu.Unlock()
}

// forgetArchivedMonth drops conversationID's month once its transcript left the archive (restored or deleted).
func forgetArchivedMonth(archiveRoot, conversationID string) {
	x := archiveIndexFor(archiveRoot)
	x.mu.Lock()
	delete(x.where, transcriptFileName(conversationID))
	x.mu.Unlock()
}

// observeArchived records what a listing of an archive folder found: plainName is in month ("" for the flat folder).
func observeArchived(archiveRoot, plainName, month string) {
	x := archiveIndexFor(archiveRoot)
	x.mu.Lock()
	defer x.mu.Unlock()
	x.loadLocked(archiveRoot)
	if x.where[plainName] == month {
		return
	}
	// A flat directory snapshot can be older than the mover's rename. Verify
	// the entry before changing the index that the mover just updated.
	if _, err := statTranscript(filepath.Join(archiveMonthPath(archiveRoot, month), plainName)); err != nil {
		return
	}
	if month == "" {
		if prior := x.where[plainName]; prior != "" {
			if _, err := statTranscript(filepath.Join(archiveMonthPath(archiveRoot, prior), plainName)); !errors.Is(err, os.ErrNotExist) {
				return
			}
		}
		delete(x.where, plainName)
	} else {
		x.where[plainName] = month
		x.months[month] = true
	}
}

// archiveActivity is zero until the conversation has a saved message.
func (facts conversationFacts) archiveActivity() time.Time {
	if facts.MessageCount == 0 {
		return time.Time{}
	}
	return facts.UpdatedAt
}

// archiveMonthFor is the month an archive of a conversation last active at lastActivity goes into; fallback (the
// transcript file's own time) when the last activity is not known.
func archiveMonthFor(lastActivity, fallback time.Time) string {
	if lastActivity.IsZero() {
		return jobfiles.MonthOf(fallback)
	}
	return jobfiles.MonthOf(lastActivity)
}

// archiveMetadata is shared by the archived list and a month's per-item delete.
func (f *TranscriptFiles) archiveMetadata(id string, facts conversationFacts) (month, archivedAt string) {
	plain, err := f.archivePath(id)
	if err != nil {
		return "", ""
	}
	var fileTime time.Time
	if info, statErr := os.Stat(plain); statErr == nil {
		fileTime = info.ModTime()
	} else if info, statErr := os.Stat(plain + gzSuffix); statErr == nil {
		fileTime = info.ModTime()
		archivedAt = fileTime.UTC().Format(time.RFC3339Nano)
	}
	dir := filepath.Dir(plain)
	if isArchiveMonthDir(dir) {
		return filepath.Base(dir), archivedAt
	}
	return archiveMonthFor(facts.archiveActivity(), fileTime), archivedAt
}

func (f *TranscriptFiles) archiveListMonth(id string, facts conversationFacts) string {
	month, _ := f.archiveMetadata(id, facts)
	return month
}
