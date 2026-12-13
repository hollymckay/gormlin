package conversation

import (
	"context"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// coldFiles is a transcript view over root in a fresh process: no summary is
// held in memory and no transcript is parsed.
func coldFiles(t *testing.T, root string) *TranscriptFiles {
	t.Helper()
	summaryBooks.Delete(summaryBookKey(root))
	files, err := NewTranscriptFiles(root)
	if err != nil {
		t.Fatal(err)
	}
	return files
}

// loadCoordinateParsedForTest is the coordinate read as it was before the
// summary could answer it: the head fact and the root fact from the parse.
func loadCoordinateParsedForTest(ctx context.Context, files *TranscriptFiles, id string) (string, int64, string, error) {
	head, err := transcriptHead(ctx, files, id)
	if err != nil {
		return "", 0, "", err
	}
	var root ConversationRoot
	if _, err := files.ReadFact(ctx, id, factRoot, &root); err != nil {
		return "", 0, "", err
	}
	return head.HeadID, head.Generation, root.StandingAgentID, nil
}

func TestCoordinateOfAMissingTranscriptIsNotFound(t *testing.T) {
	files := coldFiles(t, t.TempDir())
	_, _, _, err := loadCoordinateFrom(context.Background(), files, "nobody")
	var missing *NotFoundError
	if !errors.As(err, &missing) {
		t.Fatalf("missing transcript: %v", err)
	}
}

func checkColdCoordinate(t *testing.T, dir, id string) (firstMS, secondMS int64) {
	t.Helper()
	ctx := context.Background()
	first := coldFiles(t, dir)
	started := time.Now()
	head, generation, owner, err := loadCoordinateFrom(ctx, first, id)
	if err != nil {
		t.Fatalf("%s: %v", id, err)
	}
	firstMS = time.Since(started).Milliseconds()
	second := coldFiles(t, dir)
	started = time.Now()
	head2, generation2, owner2, err := loadCoordinateFrom(ctx, second, id)
	secondMS = time.Since(started).Milliseconds()
	if err != nil || head2 != head || generation2 != generation || owner2 != owner {
		t.Fatalf("%s: second read %q %d %q (%v), first read %q %d %q", id, head2, generation2, owner2, err, head, generation, owner)
	}
	if loads := second.loads.Load(); loads != 0 {
		t.Fatalf("%s: the coordinate of a cold transcript with a saved summary parsed it (%d loads)", id, loads)
	}
	return firstMS, secondMS
}

// TestCoordinateOfRealTranscriptCopies is the same over the copies named by
// GORMLIN_FOLD_EQUIV_DIR; summaries are saved beside the copies.
func TestCoordinateOfRealTranscriptCopies(t *testing.T) {
	dir := os.Getenv("GORMLIN_FOLD_EQUIV_DIR")
	if dir == "" {
		t.Skip("set GORMLIN_FOLD_EQUIV_DIR to a folder holding copies of real transcripts")
	}
	paths, _ := filepath.Glob(filepath.Join(dir, "gen-*.jsonl"))
	for _, path := range paths {
		raw, err := hex.DecodeString(strings.TrimSuffix(strings.TrimPrefix(filepath.Base(path), "gen-"), ".jsonl"))
		if err != nil {
			t.Fatal(err)
		}
		info, _ := os.Stat(path)
		first, second := checkColdCoordinate(t, dir, string(raw))
		t.Logf("%s (%.1f MB): first coordinate read %d ms (parse), second %d ms (summary, no parse)", filepath.Base(path)[:16], float64(info.Size())/(1<<20), first, second)
	}
}
