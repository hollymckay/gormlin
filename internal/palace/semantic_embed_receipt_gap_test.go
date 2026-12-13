//go:build !palacescale

package palace

// semantic_embed_receipt_gap_test.go - Gormlin-native; nothing ported. A
// trimming checkpoint (receipt_retention.go) keeps each model's newest receipt
// plus a global tail, so the receipt key chain (key, key#model-collision:N) can
// have holes, and the surviving own slot can sit at an N above the map's size.
// A re-run of the same command under the same model must replace that slot,
// never fill a hole before it (k_review3: 66 receipts became 67).

import (
	"context"
	"log/slog"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"
)

// trimReceipts embeds receiptDebugTail+4 receipts under model p, newer than
// everything before them, then runs one wal_size checkpoint, which trims.
func trimReceipts(t *testing.T, f *receiptKeyFixture, logs *syncBuffer, id int64) {
	t.Helper()
	for i := 0; i < receiptDebugTail+4; i++ {
		f.embed("p", "p-"+strconv.Itoa(i), id)
	}
	setCheckpointFloor(f.store, 1)
	engineTestSave(t, f.store, "next", "next", "an append past the floor starts a checkpoint")
	f.store.ckpt.wg.Wait()
	setCheckpointFloor(f.store, 1<<40)
	if !strings.Contains(logs.String(), "palace checkpoint trimmed embedding receipts") {
		t.Fatalf("no checkpoint trimmed:\n%s", checkpointLines(logs.String()))
	}
}

// reopenForEmbed opens a crash copy of dir as a live store the fixture's
// embedding server can write to; it returns the copy's directory too.
func reopenForEmbed(t *testing.T, f *receiptKeyFixture, dir string) (*receiptKeyFixture, string, *syncBuffer) {
	t.Helper()
	copied, logs := crashCopy(t, dir), &syncBuffer{}
	store, err := Open(context.Background(), copied, "main", slog.New(slog.NewTextHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug})))
	if err != nil {
		t.Fatal(err)
	}
	waitOpenSweep(t, store)
	t.Cleanup(func() { _ = store.Close() })
	setCheckpointFloor(store, 1<<40)
	return &receiptKeyFixture{t: t, store: store, url: f.url, rev: f.rev}, copied, logs
}

// requireReplacedInPlace checks that re-running c replaced the receipt at own
// and wrote no other key.
func requireReplacedInPlace(t *testing.T, before, after map[string]semanticEmbeddingReceipt, own string) {
	t.Helper()
	if len(after) != len(before) {
		t.Fatalf("re-running c changed the receipt count %d -> %d: %v", len(before), len(after), receiptModels(after))
	}
	for key := range after {
		if _, ok := before[key]; !ok {
			t.Fatalf("re-running c wrote a new key %q instead of its own %q", key, own)
		}
	}
	if after[own].CommandID != "c" || after[own].SavedAt == before[own].SavedAt {
		t.Fatalf("c's own receipt at %q was not replaced: %s -> %s", own, before[own].SavedAt, after[own].SavedAt)
	}
}

// TestEmbedRerunAfterTrimReplacesOwnSlotPastAGap is k_review3's case: the alias
// command at #1, c at #2, newer receipts, a trimming checkpoint drops #1 and
// keeps #2; after a reopen, re-running c replaces #2 and writes nothing at #1.
func TestEmbedRerunAfterTrimReplacesOwnSlotPastAGap(t *testing.T) {
	const alias = "c" + receiptCollisionSuffix + "1"
	first := guardLegacyKey + receiptCollisionSuffix + "1"
	second := guardLegacyKey + receiptCollisionSuffix + "2"
	f, dir, logs := newGuardFixture(t)
	id := engineTestSave(t, f.store, "save", "alpha", "alpha body")
	if got := guardKey(f, alias, "n"); got != first {
		t.Fatalf("the ordinary key of %q under n is %q, the review's case needs %q", alias, got, first)
	}
	legacy := f.seedLegacy(guardLegacyKey, guardLegacyKey, "m", 3, id)
	f.embed("n", alias, id)
	time.Sleep(2 * time.Millisecond)
	f.embed("n", "c", id)
	requireAliasKept(t, "after both embeds", f.receipts(), legacy, second, first, alias)

	trimReceipts(t, f, logs, id)
	trimmed := f.receipts()
	if _, ok := trimmed[first]; ok || trimmed[second].CommandID != "c" || !reflect.DeepEqual(trimmed[guardLegacyKey], legacy) {
		t.Fatalf("the trim should drop the alias at #1 and keep m's legacy and c at #2: %v", receiptModels(trimmed))
	}

	g, copied, glogs := reopenForEmbed(t, f, dir)
	before := g.receipts()
	if !reflect.DeepEqual(before, trimmed) {
		t.Fatalf("the reopen holds %v, want the trimmed %v", receiptModels(before), receiptModels(trimmed))
	}
	time.Sleep(2 * time.Millisecond)
	g.embed("n", "c", id)
	after := g.receipts()
	t.Logf("receipts before re-running c: %d, after: %d", len(before), len(after))
	requireReplacedInPlace(t, before, after, second)
	if _, ok := after[first]; ok {
		t.Fatalf("re-running c filled the hole at %q (CommandID %q)", first, after[first].CommandID)
	}
	for _, want := range []string{"stored_key=" + second, "free_key=" + first, "cause=own_slot_past_free_slot"} {
		if !strings.Contains(glogs.String(), want) {
			t.Fatalf("the gap debug line lacks %q:\n%s", want, glogs.String())
		}
	}
	replayed, _ := reopenGuard(t, copied)
	if !reflect.DeepEqual(replayed, after) {
		t.Fatalf("a WAL replay holds %v, want %v", receiptModels(replayed), receiptModels(after))
	}
}

// TestEmbedRerunFindsOwnSlotBeyondTrimmedMapSize: q's legacy receipts hold
// #1..#72 of c's chain, so c lands at #73; a real trimming checkpoint keeps one
// q receipt, and the map is smaller than 73, so a probe bounded by the map's
// size cannot reach c's slot. Re-running c must still find and replace it.
func TestEmbedRerunFindsOwnSlotBeyondTrimmedMapSize(t *testing.T) {
	f, dir, logs := newGuardFixture(t)
	id := engineTestSave(t, f.store, "save", "alpha", "alpha body")
	f.seedLegacy(guardLegacyKey, guardLegacyKey, "m", 3, id)
	holders := receiptDebugTail + 8
	for n := 1; n <= holders; n++ {
		k := guardLegacyKey + receiptCollisionSuffix + strconv.Itoa(n)
		f.seedLegacy(k, k, "q", 3, id)
	}
	f.embed("n", "c", id)
	own := guardLegacyKey + receiptCollisionSuffix + strconv.Itoa(holders+1)
	if got := f.receipts()[own]; got.CommandID != "c" || got.Profile.Model != "n" {
		t.Fatalf("c is not at %q after %d holders: %v", own, holders, receiptModels(f.receipts()))
	}

	trimReceipts(t, f, logs, id)
	before := f.receipts()
	if len(before) >= holders+1 || before[own].CommandID != "c" {
		t.Fatalf("after the trim: %d receipts, c at %q present=%v; the case needs fewer than %d with c kept",
			len(before), own, before[own].CommandID == "c", holders+1)
	}
	time.Sleep(2 * time.Millisecond)
	f.embed("n", "c", id)
	after := f.receipts()
	t.Logf("receipts before re-running c: %d (own slot #%d), after: %d", len(before), holders+1, len(after))
	requireReplacedInPlace(t, before, after, own)
	replayed, _ := reopenGuard(t, dir)
	if !reflect.DeepEqual(replayed, after) {
		t.Fatalf("a WAL replay holds %v, want %v", receiptModels(replayed), receiptModels(after))
	}
}

// TestEmbedReceiptSlotPicksLowestOwnCopy: a store written by c47181f4c can hold
// c twice in its chain (#2 and #5). The write goes to #2, #5 is left for the
// trim, and a DEBUG line says so. Keys that only look like the chain (#02, or
// another chain's #2#model-collision:1) are not c's slots.
func TestEmbedReceiptSlotPicksLowestOwnCopy(t *testing.T) {
	logs := &syncBuffer{}
	store := &Store{log: slog.New(slog.NewTextHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug}))}
	writer := store.writerStamp(context.Background(), "EmbedMemory")
	c := semanticEmbeddingReceipt{CommandID: "c", Database: "main", Writer: &writer}
	c.Profile.Model = "n"
	m := c
	m.Profile.Model = "m"
	key := embeddingReceiptKey(&writer, "c", "n")
	at := func(n string) string { return key + receiptCollisionSuffix + n }
	receipts := map[string]semanticEmbeddingReceipt{key: m, at("5"): c, at("2"): c, at("02"): c, at("2") + receiptCollisionSuffix + "1": c}
	choice := store.chooseReceiptSlot(receipts, key, c)
	if choice.slot != at("2") {
		t.Fatalf("slot = %q, want the lowest own copy %q", choice.slot, at("2"))
	}
	store.logReceiptSlotChoice(choice) // what embedAttempt does once the frame is saved
	for _, want := range []string{"cause=receipt_duplicated_in_key_chain", "stored_key=" + at("2"), "other_copies=1", "free_key=" + at("1"), "cause=own_slot_past_free_slot"} {
		if !strings.Contains(logs.String(), want) {
			t.Fatalf("the debug lines lack %q:\n%s", want, logs.String())
		}
	}
}
