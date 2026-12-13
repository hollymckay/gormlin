package palace

// receipt_slot_chain.go - Gormlin-native; nothing ported. The slots one
// embedding receipt may occupy: its key, then key+receiptCollisionSuffix+N for
// N >= 1 (chooseReceiptSlot, semantic_embed.go). A trimming checkpoint
// (receipt_retention.go) drops receipts anywhere in a chain, so a chain has
// holes and a surviving slot's N can exceed the map's size (k_review3).

import (
	"sort"
	"strconv"
	"strings"
)

// receiptChainOwn is where the same logical receipt already sits in a chain.
type receiptChainOwn struct {
	slot   string   // the lowest-N copy; "" when none
	n      int      // its N, 0 for the key itself
	others int      // how many further copies (stores written by c47181f4c), left for trimming
	other  []string // their keys, in map order; only when the caller asked to collect (DEBUG on)
}

// ownReceiptSlots finds every slot of key's chain that holds the same logical
// receipt as next (otherReceiptReason == ""), in one pass over receipts. A key
// is in the chain only if it is key itself or key+suffix+N spelled exactly as
// strconv.Itoa(N) with N >= 1, which is how firstFreeReceiptSlot spells it; a
// longer key with that prefix belongs to another chain. The lowest N wins, so
// the choice depends only on the map's contents. The other copies are counted
// always, and their keys collected only when collect is set: the keys feed one
// DEBUG field, so with palace DEBUG off (palaceDebugEnabled) nothing pays for them.
func ownReceiptSlots(receipts map[string]semanticEmbeddingReceipt, key string, next semanticEmbeddingReceipt, collect bool) receiptChainOwn {
	prefix := key + receiptCollisionSuffix
	own := receiptChainOwn{n: -1}
	for k, existing := range receipts {
		n := 0
		if k != key {
			if !strings.HasPrefix(k, prefix) {
				continue
			}
			rest := k[len(prefix):]
			v, err := strconv.Atoi(rest)
			if err != nil || v < 1 || strconv.Itoa(v) != rest {
				continue
			}
			n = v
		}
		if otherReceiptReason(existing, next) != "" {
			continue
		}
		demoted := k // the copy that is not the lowest so far
		if own.n < 0 || n < own.n {
			demoted = own.slot
			own.slot, own.n = k, n
		}
		if demoted != "" {
			own.others++
			if collect {
				own.other = append(own.other, demoted)
			}
		}
	}
	if own.n < 0 {
		own.n = 0
	}
	return own
}

// receiptChains returns the entries of receipts that lie in the chain of any
// key in keys: the key itself or key+receiptCollisionSuffix+N, N spelled as
// strconv.Itoa(N) >= 1 (the membership ownReceiptSlots tests). chooseReceiptSlot
// reads only a key's chain, so it decides the same over this subset as over
// the whole map, in one pass for a whole batch instead of one per record. A
// chain member's suffix is its last receiptCollisionSuffix: N is digits, and
// the suffix's leading '#' occurs nowhere else in it, so no later occurrence
// can start inside it.
func receiptChains(receipts map[string]semanticEmbeddingReceipt, keys map[string]bool) map[string]semanticEmbeddingReceipt {
	out := make(map[string]semanticEmbeddingReceipt, len(keys))
	for k, receipt := range receipts {
		if keys[k] {
			out[k] = receipt
			continue
		}
		at := strings.LastIndex(k, receiptCollisionSuffix)
		if at < 0 || !keys[k[:at]] {
			continue
		}
		rest := k[at+len(receiptCollisionSuffix):]
		if v, err := strconv.Atoi(rest); err == nil && v >= 1 && strconv.Itoa(v) == rest {
			out[k] = receipt
		}
	}
	return out
}

// firstFreeReceiptSlot is the first key of key's chain that receipts does not
// hold. The probed keys are pairwise distinct and the map is not written
// during the walk (the caller holds the Store lock), so at most len(receipts)
// of the len(receipts)+1 probed can be taken: the loop returns by
// n == len(receipts).
func firstFreeReceiptSlot(receipts map[string]semanticEmbeddingReceipt, key string) (string, int) {
	for n := 0; ; n++ {
		slot := key
		if n > 0 {
			slot = key + receiptCollisionSuffix + strconv.Itoa(n)
		}
		if _, taken := receipts[slot]; !taken {
			return slot, n
		}
	}
}

// receiptSlotChoice is what the slot choice decided, with the facts its DEBUG
// lines report. The choice logs nothing: those lines say the write happened
// ("replaced", "stored"), so the caller prints them with logReceiptSlotChoice
// only after the state frame is durable.
type receiptSlotChoice struct {
	slot    string // where the receipt is written
	key     string // the key the embed computed
	own     receiptChainOwn
	free    string // the chain's first empty slot
	freeN   int
	refused string // why the receipt at key is another receipt; "" when key is free or its own
	holder  semanticEmbeddingReceipt
	next    semanticEmbeddingReceipt
}

// logReceiptSlotChoice says, at DEBUG, what a persisted write did to its key
// chain: landed in its own slot past a hole, found the same receipt more than
// once, or was stored beside another receipt that holds its key.
func (s *Store) logReceiptSlotChoice(c receiptSlotChoice) {
	if s == nil || s.log == nil {
		return
	}
	next := c.next
	if c.own.slot != "" && c.freeN < c.own.n {
		s.log.Debug("palace embedding receipt replaced in its own slot past a free slot in its key chain",
			"module", "palace", "action", "embed", "command_id", next.CommandID, "database", next.Database, "memory_id", next.MemoryID,
			"receipt_key", c.key, "stored_key", c.own.slot, "free_key", c.free, "cause", "own_slot_past_free_slot",
			"effect", "own receipt replaced in place; the free slot stays empty")
	}
	if c.own.slot != "" && c.own.others > 0 {
		sort.Strings(c.own.other) // collected only when palace DEBUG was on at the choice; else nil
		s.log.Debug("palace embedding receipt held in several slots of its key chain; the lowest is replaced",
			"module", "palace", "action", "embed", "command_id", next.CommandID, "database", next.Database, "memory_id", next.MemoryID,
			"receipt_key", c.key, "stored_key", c.own.slot, "other_copies", c.own.others, "other_keys", c.own.other,
			"cause", "receipt_duplicated_in_key_chain", "effect", "other copies kept unchanged until a checkpoint trim drops them")
	}
	if c.refused != "" {
		existingWriter := "legacy"
		if c.holder.Writer != nil {
			existingWriter = receiptPrincipal(*c.holder.Writer)
		}
		s.log.Debug("palace embedding receipt key held by another receipt; receipt stored under a disambiguated key",
			"module", "palace", "action", "embed", "command_id", next.CommandID, "database", next.Database, "memory_id", next.MemoryID,
			"receipt_key", c.key, "stored_key", c.slot, "reason", c.refused, "existing_model", canonicalEmbeddingModel(c.holder.Profile.Model),
			"new_model", canonicalEmbeddingModel(next.Profile.Model), "existing_command_id", c.holder.CommandID, "existing_writer", existingWriter,
			"cause", "receipt_key_held_by_another_receipt", "effect", "existing receipt kept; new receipt stored beside it")
	}
}
