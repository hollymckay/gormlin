package conversation

import (
	"container/list"
	"log/slog"
	"sync/atomic"
	"time"

	"github.com/jeffpierce/gormlin/internal/seam"
)

// The parse cache bounds what TranscriptFiles.open holds. A parsed state is
// exactly its file's lines (an append writes the file, then the state), so a
// state the cache drops is parsed again from disk by the next reader and
// answers the same. Before this the map kept every transcript any reader ever
// parsed until the process ended: the first-boot run evidence export of 121
// runs left 1.26 GB of parsed transcripts in it (gormlin_bugs:275).
//
// The budget counts transcript file bytes; the parsed state costs a few times
// that in heap. Conversations in use (liveTranscriptPins: an open chat, a
// running turn, a waiting inbox item) are never dropped, and count against the
// budget like the rest, so a budget filled by them drops everything else.
var transcriptCacheBudget int64 = 256 << 20 // a var only so a test can make it small

type parseCache struct {
	order   *list.List // of *cacheEntry; front is the most recently used
	entries map[string]*list.Element
	bytes   int64
	// evicted keeps, for a conversation the cache dropped, what its first
	// parse in this process derived and a re-parse must not derive again
	// (stateParsed). Ids and inbox item ids only, never transcript bodies.
	evicted map[string]evictedMemo
	// evicting is set while one eviction pass runs (startEviction).
	evicting     atomic.Bool
	evictions    atomic.Int64
	evictedBytes atomic.Int64
}

type cacheEntry struct {
	id       string
	state    *transcriptFileState
	bytes    int64
	lastUsed time.Time
}

type evictedMemo struct {
	inboxIDs map[seam.OpaqueID]struct{}
	inboxErr error
}

// The methods named *Locked run with TranscriptFiles.mapMu held.

func (c *parseCache) touchLocked(id string) {
	if el := c.entries[id]; el != nil {
		el.Value.(*cacheEntry).lastUsed = time.Now()
		c.order.MoveToFront(el)
	}
}

// putLocked records a state the cache now holds and says whether the cache
// is over its budget.
func (c *parseCache) putLocked(id string, state *transcriptFileState, bytes int64) bool {
	if c.order == nil {
		c.order, c.entries = list.New(), map[string]*list.Element{}
	}
	c.dropLocked(id)
	c.entries[id] = c.order.PushFront(&cacheEntry{id: id, state: state, bytes: bytes, lastUsed: time.Now()})
	c.bytes += bytes
	return c.bytes > transcriptCacheBudget
}

func (c *parseCache) dropLocked(id string) {
	el := c.entries[id]
	if el == nil {
		return
	}
	c.bytes -= el.Value.(*cacheEntry).bytes
	c.order.Remove(el)
	delete(c.entries, id)
}

// takeEvicted returns, and forgets, what the cache kept of a conversation it
// dropped; false when the cache did not drop it.
func (f *TranscriptFiles) takeEvicted(id string) (evictedMemo, bool) {
	f.mapMu.Lock()
	defer f.mapMu.Unlock()
	memo, ok := f.cache.evicted[id]
	delete(f.cache.evicted, id)
	return memo, ok
}

// forgetEvicted drops every memo, for a deliberate reopen that re-derives
// each transcript from disk (refreshTranscriptFiles).
func (f *TranscriptFiles) forgetEvicted() {
	f.mapMu.Lock()
	defer f.mapMu.Unlock()
	f.cache.evicted = nil
}

// startEviction runs one eviction pass in the background unless one runs.
// The caller may hold a conversation lock: the pass reads what is in use
// (live, journal and inbox locks) with no transcript lock held, so it is never
// part of a lock cycle, and it only TryLocks a victim's lock.
func (f *TranscriptFiles) startEviction() {
	if f.cache.evicting.CompareAndSwap(false, true) {
		go f.evictPass()
	}
}

type evictCandidate struct {
	id       string
	state    *transcriptFileState
	bytes    int64
	lastUsed time.Time
}

// evictPass drops the least recently used conversations that are not in use
// until the cache is within its budget. A conversation whose lock is held is
// being read or written right now; it is skipped, not waited for.
func (f *TranscriptFiles) evictPass() {
	defer f.cache.evicting.Store(false)
	started := time.Now()
	f.mapMu.Lock()
	before := f.cache.bytes
	var oldest []evictCandidate
	if f.cache.order != nil {
		for el := f.cache.order.Back(); el != nil; el = el.Prev() {
			e := el.Value.(*cacheEntry)
			oldest = append(oldest, evictCandidate{e.id, e.state, e.bytes, e.lastUsed})
		}
	}
	f.mapMu.Unlock()
	if before <= transcriptCacheBudget {
		return
	}
	pins := liveTranscriptPins()
	var evicted, inUse, busy int
	var freed, inUseBytes int64
	for _, c := range oldest {
		if before-freed <= transcriptCacheBudget {
			break
		}
		if _, pinned := pins[c.id]; pinned {
			inUse++
			inUseBytes += c.bytes
			continue
		}
		entry := f.convEntry(c.id)
		if !entry.state.TryLock() {
			busy++
			continue
		}
		dropped := f.evictLocked(c.id, c.state)
		entry.state.Unlock()
		if !dropped {
			continue
		}
		evicted++
		freed += c.bytes
		f.cache.evictions.Add(1)
		f.cache.evictedBytes.Add(c.bytes)
		slog.Default().Debug("conversation transcript cache evicted", "module", string(seam.ModuleConversation),
			"conversation_id", c.id, "bytes", c.bytes, "cause", "over_budget", "idle_ms", time.Since(c.lastUsed).Milliseconds(),
			"budget_bytes", transcriptCacheBudget)
	}
	f.mapMu.Lock()
	after, held := f.cache.bytes, len(f.cache.entries)
	f.mapMu.Unlock()
	slog.Default().Debug("conversation transcript cache pass", "module", string(seam.ModuleConversation),
		"bytes_before", before, "bytes_after", after, "conversations_held", held, "evicted", evicted, "freed_bytes", freed,
		"kept_in_use", inUse, "kept_in_use_bytes", inUseBytes, "kept_lock_busy", busy, "budget_bytes", transcriptCacheBudget,
		"elapsed_ms", time.Since(started).Milliseconds())
}

// evictLocked drops the cached state while it is still the one the pass saw
// and keeps its first-parse memo. The caller holds the conversation's lock.
func (f *TranscriptFiles) evictLocked(id string, seen *transcriptFileState) bool {
	f.mapMu.Lock()
	defer f.mapMu.Unlock()
	if f.open[id] != seen {
		return false
	}
	delete(f.open, id)
	f.cache.dropLocked(id)
	if f.cache.evicted == nil {
		f.cache.evicted = map[string]evictedMemo{}
	}
	f.cache.evicted[id] = evictedMemo{inboxIDs: seen.loadedInboxIdentities, inboxErr: seen.loadedInboxIdentityError}
	return true
}

// TranscriptCacheStats is the parse cache of the open transcript folder, for
// the runtime receipt. ok is false before any transcript folder is open.
type TranscriptCacheStats struct {
	Conversations int
	Bytes         int64
	BudgetBytes   int64
	Evictions     int64
	EvictedBytes  int64
}

func ReadTranscriptCacheStats() (TranscriptCacheStats, bool) {
	f := defaultTranscriptFiles()
	if f == nil {
		return TranscriptCacheStats{}, false
	}
	f.mapMu.Lock()
	out := TranscriptCacheStats{Conversations: len(f.open), Bytes: f.cache.bytes, BudgetBytes: transcriptCacheBudget}
	f.mapMu.Unlock()
	out.Evictions, out.EvictedBytes = f.cache.evictions.Load(), f.cache.evictedBytes.Load()
	return out, true
}
