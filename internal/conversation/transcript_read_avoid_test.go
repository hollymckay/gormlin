package conversation

import (
	"context"
	"testing"

	"github.com/jeffpierce/gormlin/internal/seam"
)

func TestLineKindReadsTheEnvelopeWithoutDecoding(t *testing.T) {
	for line, want := range map[string]string{
		`{"version":1,"entry_id":"e","kind":"message","conversation_id":"c"}`: "message",
		`{"version":1,"entry_id":"e","kind":"fact","fact":"root"}`:            "fact",
		`{"no":"kind here"}`:    "",
		`{"kind":"unterminated`: "",
	} {
		if got := lineKind([]byte(line)); got != want {
			t.Errorf("lineKind(%s) = %q, want %q", line, got, want)
		}
	}
}

func TestHistoricalTranscriptIsReadOncePerArchivedFile(t *testing.T) {
	root := t.TempDir()
	b := &corpusBuilder{id: "hist-cache"}
	b.start()
	b.turn(1)
	writeCorpusFile(t, root, b.id, b.lines)
	files, err := NewTranscriptFiles(root)
	if err != nil {
		t.Fatal(err)
	}
	if err = files.moveToArchive(b.id); err != nil {
		t.Fatal(err)
	}
	store := &Store{transcriptFiles: files}
	ctx := context.Background()
	logs := captureLog(t)
	parsedBytes := func() (n int) {
		for _, rec := range logs.records("conversation transcript parsed") {
			if rec["bytes"].(float64) > 0 {
				n++
			}
		}
		return n
	}
	first, err := store.LoadHistoricalTranscript(ctx, seam.OpaqueID(b.id))
	if err != nil || len(first.Entries) == 0 || parsedBytes() != 1 {
		t.Fatalf("first read: entries=%d err=%v archived parses=%d (want 1)", len(first.Entries), err, parsedBytes())
	}
	second, err := store.LoadHistoricalTranscript(ctx, seam.OpaqueID(b.id))
	if err != nil || len(second.Entries) != len(first.Entries) || parsedBytes() != 1 {
		t.Fatalf("second read: entries=%d err=%v archived parses=%d (want still 1)", len(second.Entries), err, parsedBytes())
	}
	// A restored (live) conversation is read live, never from the archive's copy.
	if _, ok := archivedKeyOf(files, "no-such-conversation"); ok {
		t.Fatal("a conversation with no archived file has an archived key")
	}
}
