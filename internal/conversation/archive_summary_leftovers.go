package conversation

import (
	"context"
	"os"
	"path/filepath"
)

// RemoveLeftoverArchiveSummaries removes the summaries/ folders earlier
// builds saved beside transcripts (active and archived). Summaries are kept
// in memory only now (transcript_summary_book.go), so nothing reads these
// files. It says how many files it removed.
func (s *Store) RemoveLeftoverArchiveSummaries(ctx context.Context) (int, error) {
	files, err := settledFiles(s.transcriptFiles)
	if err != nil {
		return 0, err
	}
	removed := 0
	for _, dir := range append([]string{files.root}, archiveDirs(files.archiveRoot())...) {
		if err := ctx.Err(); err != nil {
			return removed, err
		}
		folder := filepath.Join(dir, summaryFolder)
		entries, err := os.ReadDir(folder)
		if err != nil {
			continue
		}
		if err := os.RemoveAll(folder); err != nil {
			s.log.Info("conversation: old summary folder not removed", "module", "conversation", "folder", folder, "cause", err.Error())
			continue
		}
		removed += len(entries)
	}
	if removed > 0 {
		s.log.Info("conversation: old summary files removed", "module", "conversation", "removed", removed)
	}
	return removed, nil
}
