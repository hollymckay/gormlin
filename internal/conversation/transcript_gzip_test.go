package conversation

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/jeffpierce/gormlin/internal/seam"
)

// makeLegacyArchive turns an archived transcript stored compressed into the plain file an archive made
// before compression holds, so tests can exercise both stored forms. path is the plain archive path.
func makeLegacyArchive(t *testing.T, path string) {
	t.Helper()
	if _, _, err := copyThroughTemp(path+gzSuffix, path, gunzipTransform); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(path + gzSuffix); err != nil {
		t.Fatal(err)
	}
}

func gzipTestFiles(t *testing.T, id string) (*TranscriptFiles, string, []byte) {
	t.Helper()
	files, err := NewTranscriptFiles(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if err = files.AppendFact(ctx, id, factRoot, ConversationRoot{StandingAgentID: "agent"}); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 200; i++ {
		if err = files.AppendFact(ctx, id, FactPlan, map[string]string{"note": fmt.Sprintf("word-%d-end repeated words compress well", i)}); err != nil {
			t.Fatal(err)
		}
	}
	path, _, _ := files.path(id)
	body, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	files.dropOpen(id) // later reads parse the file as it is
	return files, path, body
}

// Archiving stores the transcript compressed and removes the active file; unarchiving restores it byte for byte.
func TestArchiveCompressesAndUnarchiveRestoresByteIdentical(t *testing.T) {
	files, path, want := gzipTestFiles(t, "c1")
	ctx := context.Background()
	sizes, err := files.moveToArchiveSized("c1")
	if err != nil {
		t.Fatal(err)
	}
	archived := mustArchivePath(t, files, "c1")
	if _, err = os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("active transcript still there: %v", err)
	}
	if _, err = os.Stat(archived); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("a plain archive copy was written: %v", err)
	}
	info, err := os.Stat(archived + gzSuffix)
	if err != nil {
		t.Fatalf("no compressed archive copy: %v", err)
	}
	if sizes.original != int64(len(want)) || sizes.compressed != info.Size() || sizes.compressed >= sizes.original {
		t.Fatalf("sizes %+v, file is %d bytes of %d", sizes, info.Size(), len(want))
	}
	view, err := files.archiveView()
	if err != nil {
		t.Fatal(err)
	}
	if ids, _ := view.ConversationIDs(ctx); len(ids) != 1 || ids[0] != "c1" {
		t.Fatalf("archive ids = %v", ids)
	}
	if err = files.moveFromArchive("c1"); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(got, want) {
		t.Fatalf("restored transcript differs from the archived one (err %v, %d bytes, want %d)", err, len(got), len(want))
	}
	if _, err = os.Stat(archived + gzSuffix); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("compressed copy left after unarchive: %v", err)
	}
}

// An archive made before compression is a plain file; it is read, listed and unarchived as it always was.
func TestLegacyPlainArchiveStaysReadable(t *testing.T) {
	files, path, want := gzipTestFiles(t, "c1")
	if err := files.moveToArchive("c1"); err != nil {
		t.Fatal(err)
	}
	archived := mustArchivePath(t, files, "c1")
	makeLegacyArchive(t, archived)
	view, err := files.archiveView()
	if err != nil {
		t.Fatal(err)
	}
	if ids, _ := view.ConversationIDs(context.Background()); len(ids) != 1 {
		t.Fatalf("plain archive not listed: %v", ids)
	}
	if err = files.moveFromArchive("c1"); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(path); !bytes.Equal(got, want) {
		t.Fatal("plain archive restored differently")
	}
}

// A crash between two steps leaves the transcript readable (at most a duplicate) and a repeat finishes the job.
func TestArchiveCrashBetweenStepsLeavesReadableTranscript(t *testing.T) {
	crash := errors.New("simulated crash")
	for _, step := range []string{"temp_written", "compressed_copy_in_place"} {
		t.Run(step, func(t *testing.T) {
			files, path, want := gzipTestFiles(t, "c1")
			ctx := context.Background()
			archiveCrashHook = func(s string) error {
				if s == step {
					return crash
				}
				return nil
			}
			t.Cleanup(func() { archiveCrashHook = nil })
			if err := files.moveToArchive("c1"); !errors.Is(err, crash) {
				t.Fatalf("archive = %v, want the injected crash", err)
			}
			archiveCrashHook = nil
			if got, err := os.ReadFile(path); err != nil || !bytes.Equal(got, want) {
				t.Fatalf("active transcript damaged by the crash: %v", err)
			}
			if ids, _ := files.ConversationIDs(ctx); len(ids) != 1 {
				t.Fatalf("conversation lost from the active listing: %v", ids)
			}
			view, _ := files.archiveView()
			if ids, _ := view.ConversationIDs(ctx); len(ids) != 0 {
				t.Fatalf("a leftover duplicate is listed as a second conversation: %v", ids)
			}
			if _, err := files.Lines(ctx, "c1"); err != nil {
				t.Fatalf("active transcript unreadable: %v", err)
			}
			if err := files.moveToArchive("c1"); err != nil {
				t.Fatalf("repeat of the archive: %v", err)
			}
			if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("active transcript left after the repeat: %v", err)
			}
			leftovers, _ := filepath.Glob(filepath.Join(files.archiveRoot(), ".*.tmp"))
			if len(leftovers) != 0 {
				t.Fatalf("temporary files left: %v", leftovers)
			}
			if err := files.moveFromArchive("c1"); err != nil {
				t.Fatal(err)
			}
			if got, _ := os.ReadFile(path); !bytes.Equal(got, want) {
				t.Fatal("restored transcript differs")
			}
		})
	}
}

// A crash after the unarchive's rename leaves both copies; the active one is the conversation's and the
// leftover is removed by the next unarchive.
func TestUnarchiveCrashLeavesActiveTranscriptAndRepeatRemovesTheLeftover(t *testing.T) {
	files, path, want := gzipTestFiles(t, "c1")
	if err := files.moveToArchive("c1"); err != nil {
		t.Fatal(err)
	}
	crash := errors.New("simulated crash")
	archiveCrashHook = func(s string) error {
		if s == "expanded_copy_in_place" {
			return crash
		}
		return nil
	}
	t.Cleanup(func() { archiveCrashHook = nil })
	if err := files.moveFromArchive("c1"); !errors.Is(err, crash) {
		t.Fatalf("unarchive = %v, want the injected crash", err)
	}
	archiveCrashHook = nil
	if got, _ := os.ReadFile(path); !bytes.Equal(got, want) {
		t.Fatal("restored transcript differs")
	}
	view, _ := files.archiveView()
	if ids, _ := view.ConversationIDs(context.Background()); len(ids) != 0 {
		t.Fatalf("leftover compressed copy listed as archived: %v", ids)
	}
	if removed, err := files.dropArchivedDuplicate("c1"); err != nil || !removed {
		t.Fatalf("dropArchivedDuplicate = %v, %v", removed, err)
	}
	if _, err := os.Stat(mustArchivePath(t, files, "c1") + gzSuffix); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("leftover still there: %v", err)
	}
}

// Through the Store: an archived conversation is listed, opened and restored compressed or plain, and the
// archive log line carries the sizes.
func TestStoreArchivedConversationReadsCompressedAndPlain(t *testing.T) {
	ctx := context.Background()
	s, from, _ := rehomeFixture(t)
	files, err := s.archiveFiles()
	if err != nil {
		t.Fatal(err)
	}
	path, _, _ := files.path(string(from.ConversationID))
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.ArchiveConversation(ctx, seam.ConversationArchiveCommand{ConversationID: from.ConversationID, By: "operator"}); err != nil {
		t.Fatal(err)
	}
	archived := mustArchivePath(t, files, string(from.ConversationID))
	if _, err = os.Stat(archived + gzSuffix); err != nil {
		t.Fatalf("not stored compressed: %v", err)
	}
	for _, form := range []string{"compressed", "plain"} {
		if form == "plain" {
			makeLegacyArchive(t, archived)
		}
		if _, err = readHistoricalCoordinate(ctx, from.ConversationID); err != nil {
			t.Fatalf("%s archived conversation does not open: %v", form, err)
		}
		list, err := s.ListArchivedConversations(ctx)
		if err != nil || len(list.Conversations) != 1 || list.Conversations[0].ConversationID != from.ConversationID {
			t.Fatalf("%s archive list = %+v, %v", form, list, err)
		}
	}
	if _, err = s.UnarchiveConversation(ctx, seam.ConversationArchiveCommand{ConversationID: from.ConversationID, By: "operator"}); err != nil {
		t.Fatal(err)
	}
	if after, _ := os.ReadFile(path); !bytes.Equal(after, before) {
		t.Fatal("unarchived transcript differs from the original")
	}
}

func mustArchivePath(t *testing.T, files *TranscriptFiles, id string) string {
	t.Helper()
	path, err := files.archivePath(id)
	if err != nil {
		t.Fatal(err)
	}
	return path
}
