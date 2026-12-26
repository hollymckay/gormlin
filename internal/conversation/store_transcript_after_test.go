package conversation

import (
	"context"

	"testing"
	"time"

	"github.com/jeffpierce/gormlin/internal/seam"
)

// What this shows (gormlin_bugs:654): a turn that starts from a saved summary
// covering generation 37 of a 40-turn conversation copies generations 37-40,
// not all 40, and its transcript says what it left unread.
func TestLoadTranscriptAfterReadsOnlyPastTheFloor(t *testing.T) {
	const turns, floor = 40, 37
	dir := t.TempDir()
	writeProfileTranscript(t, dir, 0, turns, time.Date(2026, 3, 1, 0, 0, 0, 0, time.UTC))
	files, err := NewTranscriptFiles(dir)
	if err != nil {
		t.Fatal(err)
	}
	store := &Store{transcriptFiles: files}
	id := seam.OpaqueID(profileConversationID(0))

	after, err := store.LoadTranscriptAfter(context.Background(), id, floor)
	if err != nil {
		t.Fatal(err)
	}
	whole, err := store.LoadTranscript(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	if after.HistoryFloor != floor || whole.HistoryFloor != 0 {
		t.Fatalf("history floor = %d (after), %d (whole); want %d, 0", after.HistoryFloor, whole.HistoryFloor, floor)
	}
	if after.Conversation != whole.Conversation {
		t.Fatalf("head differs: %+v vs %+v", after.Conversation, whole.Conversation)
	}
	var got []int
	for _, e := range after.Entries {
		got = append(got, e.ConversationGeneration)
	}
	// floor itself is the kept boundary entry; everything above it follows.
	want := []int{37, 38, 39, 40}
	if len(got) != len(want) {
		t.Fatalf("generations read = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("generations read = %v, want %v", got, want)
		}
	}
	last := after.Entries[len(after.Entries)-1]
	wholeLast := whole.Entries[len(whole.Entries)-1]
	if last.MessageID != wholeLast.MessageID || !last.CreatedAt.Equal(wholeLast.CreatedAt) {
		t.Fatalf("last entry differs from the whole read: %s at %s vs %s at %s", last.MessageID, last.CreatedAt, wholeLast.MessageID, wholeLast.CreatedAt)
	}

	// A floor above every turn still keeps the newest one, so "the last message" is exact.
	top, err := store.LoadTranscriptAfter(context.Background(), id, turns)
	if err != nil {
		t.Fatal(err)
	}
	if len(top.Entries) != 1 || top.Entries[0].ConversationGeneration != turns {
		t.Fatalf("floor at the head read %d entries, want only generation %d", len(top.Entries), turns)
	}
}
