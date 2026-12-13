package palace

import (
	"fmt"
	"testing"

	"github.com/jeffpierce/gormlin/internal/seam"
)

// receiptChains keeps exactly what chooseReceiptSlot reads, so a choice over
// it equals the choice over the whole map: same slot, same own copy and
// count, same first free slot, same refusal. The map mixes each key's chain
// (with holes, duplicate copies and another model's receipt) with decoys that
// share a prefix but are not chain members.
func TestReceiptChainsChooseAsTheWholeMap(t *testing.T) {
	model := func(m string) semanticEmbeddingReceipt {
		return semanticEmbeddingReceipt{CommandID: "cmd", Profile: seam.PalaceEmbeddingProfile{Model: m}}
	}
	mine, other := model("remote-embed"), model("old-embed")
	at := func(key string, n int) string { return fmt.Sprintf("%s%s%d", key, receiptCollisionSuffix, n) }
	receipts := map[string]semanticEmbeddingReceipt{}
	var keys []string
	for i := 0; i < 40; i++ {
		key := fmt.Sprintf("receipt-key-%02d", i)
		keys = append(keys, key)
		switch i % 5 {
		case 0: // free
		case 1: // own receipt at the key
			receipts[key] = mine
		case 2: // another model holds the key; own copies past a hole, twice
			receipts[key], receipts[at(key, 2)], receipts[at(key, 4)] = other, mine, mine
		case 3: // another model at the key and slot 1
			receipts[key], receipts[at(key, 1)] = other, other
		case 4: // decoys only: not chain members
			receipts[key+receiptCollisionSuffix+"01"] = mine
			receipts[key+receiptCollisionSuffix+"0"] = mine
			receipts[key+receiptCollisionSuffix+"x"] = mine
			receipts[key+"x"+receiptCollisionSuffix+"1"] = mine
			receipts[at(key, 1)+receiptCollisionSuffix+"2"] = mine
		}
	}
	for i := 0; i < 1000; i++ {
		receipts[fmt.Sprintf("unrelated-%d", i)] = mine
	}
	want := map[string]bool{}
	for _, key := range keys {
		want[key] = true
	}
	chains := receiptChains(receipts, want)
	if len(chains) == 0 || len(chains) >= len(receipts) {
		t.Fatalf("chains holds %d of %d receipts", len(chains), len(receipts))
	}
	var store *Store
	for _, key := range keys {
		full := store.chooseReceiptSlot(receipts, key, mine)
		sub := store.chooseReceiptSlot(chains, key, mine)
		if full.slot != sub.slot || full.own.slot != sub.own.slot || full.own.n != sub.own.n || full.own.others != sub.own.others ||
			full.free != sub.free || full.freeN != sub.freeN || full.refused != sub.refused {
			t.Fatalf("%s: whole map chose %+v, chains chose %+v", key, full, sub)
		}
	}
}

// The commit's slot choices for one wave at vgc's scale: 512 records against
// 300,000 receipts, per record over the whole map (before) and over the
// batch's chains (after).
func BenchmarkReceiptSlotsForAWave(b *testing.B) {
	receipts := make(map[string]semanticEmbeddingReceipt, 300000)
	r := semanticEmbeddingReceipt{CommandID: "cmd", Profile: seam.PalaceEmbeddingProfile{Model: "remote-embed"}}
	for i := 0; i < 300000; i++ {
		receipts[fmt.Sprintf("receipt-%06d", i)] = r
	}
	keys := map[string]bool{}
	var list []string
	for i := 0; i < 512; i++ {
		k := fmt.Sprintf("new-%03d", i)
		keys[k], list = true, append(list, k)
	}
	var store *Store
	b.Run("whole_map_per_record", func(b *testing.B) {
		for b.Loop() {
			for _, k := range list {
				store.chooseReceiptSlot(receipts, k, r)
			}
		}
	})
	b.Run("chains_once_per_wave", func(b *testing.B) {
		for b.Loop() {
			chains := receiptChains(receipts, keys)
			for _, k := range list {
				store.chooseReceiptSlot(chains, k, r)
			}
		}
	})
}
