package jobfiles

import (
	"io/fs"
	"strings"
	"time"
)

// A retained scan opens an envelope file only when it changed since a scan
// last read it. Each envelope a scan read is kept with the identity its
// directory listing gave it (size and modification time). A later scan that
// lists the same identity answers from the kept entry. Another identity (a
// write by this store or by another process) makes the scan read the file
// again, and every write, move or delete of a job through this store also
// drops what was kept for it (noteRetainedChangeLocked), so a filesystem with
// coarse modification times cannot hide a change made here.
//
// An entry a checking scan kept (validatedOnly) holds only the envelope, with
// no body: it answers only a scan that presents the read sequence which
// validated the bytes (ScanCheckedChildren), and only while the file has the
// same identity. A hot child body is never kept: later walks use that
// validation entry instead of the body.
type scannedEnvelope struct {
	size    int64
	modTime time.Time
	entry   RetainedEntry
	kind    string // the kind folder it was listed in
	cost    int64  // what it counts against the bounds
}

// RetainedScanCounts is what one scan did: the envelope files it listed, the
// ones it opened and read, the ones answered from an earlier read, the ones
// read from their other home because they moved after the listing, and the
// ones that were deleted after it and are left out.
type RetainedScanCounts struct {
	Listed int
	Read   int
	Kept   int
	Moved  int
	Gone   int
	// NotKept is how many entries read were not kept for the next scan because the cache bounds were full.
	NotKept int
	// ArchivedSkipped is how many archived envelopes ScanRetainedHot named without opening.
	ArchivedSkipped int
	// StampMoved is true when some job was written, moved or deleted while the
	// scan ran. It is information for a log line, never a reason to fail or restart.
	StampMoved bool
	// LockHeld is the total time the scan held the jobs-home mutex (kept-entry checks and cache stores; the
	// files themselves are read outside it).
	LockHeld time.Duration
}

func scanKey(folder, id string) string { return folder + "/" + id }

// The kept entries are bounded by the bodies they hold. Scans that repeat are of one kind each (the goal list,
// the child roster and closeout checks, a conversation's pending command results); every kind's folder may keep
// up to scanKindBytes and all together up to scanCacheBytes, and a single entry larger than scanEntryBytes is never
// kept. scanCheckedReserve of the total is held for the roster's hot child validation entries, which charge no
// body; every other entry, of every kind, charges at most scanBodyBytes. An entry that does not fit is simply
// read again by the next scan (counts.NotKept). Before the kind folders a scan of any kind read every job, and
// this cache held all their bodies (214 MB live heap).
const (
	scanCacheBytes     = 64 << 20
	scanCheckedReserve = 4 << 20                             // held for hot child validation entries (validatedOnly), which hold no body
	scanBodyBytes      = scanCacheBytes - scanCheckedReserve // what every other entry may charge together
	scanKindBytes      = 24 << 20
	scanEntryBytes     = 4 << 20
	scanEntryCost      = 512 // the map entry and envelope fields besides the body
)

func scanCost(entry *RetainedEntry) int64 { return int64(len(entry.Job.Body)) + scanEntryCost }

// scanEnvelopeCost is what a validatedOnly entry (kept without its body) charges: the map entry and the
// envelope fields, plus the variable envelope strings it actually holds. Counting the strings keeps a set
// of long titles from being charged as so many bare map entries.
func scanEnvelopeCost(job *Job) int64 {
	return scanEntryCost + int64(len(job.ID)+len(job.Kind)+len(job.Title)+len(job.State)+len(job.Cause)+
		len(job.Owner.ConversationID)+len(job.Owner.StandingAgentID))
}

// dropScannedLocked forgets one kept entry and what it counted against the bounds.
func (root *rootAuthority) dropScannedLocked(key string) {
	kept, ok := root.scanned[key]
	if !ok {
		return
	}
	delete(root.scanned, key)
	root.scannedBytes -= kept.cost
	root.scannedKindBytes[kept.kind] -= kept.cost
	if kept.entry.validatedOnly {
		root.scannedCheckedBytes -= kept.cost
	}
}

// initScanMapsLocked makes the kept-entry maps on first use.
func (root *rootAuthority) initScanMapsLocked() {
	if root.scanned == nil {
		root.scanned = make(map[string]scannedEnvelope)
		root.scannedKindBytes = make(map[string]int64)
	}
}

// forgetScannedLocked drops what scans kept for id in every folder of its kind that can hold it (kindHomes).
func (s *Store) forgetScannedLocked(id, kind string) {
	for _, home := range s.kindHomes(kind) {
		s.dropScannedLocked(scanKey(home, id))
	}
}

// scanCacheSizeLocked is how many entries are kept and the bytes they count.
func (root *rootAuthority) scanCacheSizeLocked() (int, int64) {
	return len(root.scanned), root.scannedBytes
}

// keptScanLocked is the entry kept for folder/id when the file still has the
// identity it had when it was read. A validatedOnly entry answers only a scan
// whose checked predicate confirms that this exact read sequence was
// validated; checked is a pure predicate on the caller's snapshot, called
// under the lock and only for a nonzero kept sequence. A scan without checked
// never uses cached data, and a checked scan does not accept a problem another
// reader cached: it reads the file itself.
func (root *rootAuthority) keptScanLocked(folder, id string, info fs.FileInfo, kind string, checked func(id string, readSeq uint64) bool) (RetainedEntry, bool) {
	kept, ok := root.scanned[scanKey(folder, id)]
	if !ok || info == nil || kept.size != info.Size() || !kept.modTime.Equal(info.ModTime()) {
		return RetainedEntry{}, false
	}
	if kept.entry.validatedOnly {
		if checked == nil || kept.entry.ReadSeq == 0 || !checked(id, kept.entry.ReadSeq) {
			return RetainedEntry{}, false // no body kept, and this scan did not show that read was validated
		}
		return kept.entry, true
	}
	if checked != nil && kept.entry.Problem != "" {
		return RetainedEntry{}, false // a cached problem is not this scan's validation of the bytes
	}
	if kept.entry.headerOnly && (kind == "" || kept.entry.Job.Kind == kind) {
		return RetainedEntry{}, false // kept without a body, and this scan wants one
	}
	return kept.entry, true
}

// keepScanLocked keeps an entry read from a file whose content alone decided it, within the bounds; false when
// it was not kept. A placement problem depends on the other home, so it is never kept. checking marks a scan
// that gave keptScanLocked a validation predicate: such a scan keeps the envelope of a hot child read and no
// body (validatedOnly), so a later walk can present the same sequence instead of buying the body again, and
// it reuses the sequence another checking walk already published for the same bytes. A scan that did not ask
// for validation never keeps a hot child body and never takes away a validation entry, so concurrent walks of
// other parent scopes cannot evict it. A validation problem is never kept: the next walk must read the file.
func (root *rootAuthority) keepScanLocked(folder, id string, info fs.FileInfo, entry *RetainedEntry, checking bool) bool {
	if info == nil || entry.Problem == RetainedAmbiguous || entry.Problem == RetainedInvalidIdentity {
		return true // not a cacheable read at all; not counted as left out
	}
	key, kind := scanKey(folder, id), homeKind(folder)
	existing, ok := root.scanned[key]
	sameIdentity := ok && existing.size == info.Size() && existing.modTime.Equal(info.ModTime())
	validated := ok && existing.entry.validatedOnly
	if checking && entry.Problem != "" {
		if ok && !sameIdentity {
			root.dropScannedLocked(key) // the file changed: what was kept for its earlier bytes is dead
		}
		return true // not a cacheable validation: the next walk must read the file again
	}
	if checking && hotChildBody(folder, kind, entry) { // another kind's file is kept as any other scan keeps it
		if sameIdentity && validated && existing.entry.ReadSeq != 0 {
			// This read's bytes were already published by another walk. Reuse its sequence for this walk's
			// response and leave the entry as it is, so both walks report the same read of the same bytes.
			entry.validatedOnly, entry.ReadSeq = true, existing.entry.ReadSeq
			return true
		}
		root.dropScannedLocked(key)
		cached := *entry
		cached.validatedOnly, cached.Job.Body = true, nil // the cache keeps the envelope only; the caller keeps the body
		cost := scanEnvelopeCost(&cached.Job)
		if cost > scanEntryBytes || root.scannedCheckedBytes+cost > scanCheckedReserve || root.scannedBytes+cost > scanCacheBytes {
			return false
		}
		root.initScanMapsLocked()
		root.scanReads++
		cached.ReadSeq = root.scanReads
		entry.validatedOnly, entry.ReadSeq = true, cached.ReadSeq
		root.scanned[key] = scannedEnvelope{size: info.Size(), modTime: info.ModTime(), entry: cached, kind: kind, cost: cost}
		root.scannedBytes += cost
		root.scannedKindBytes[kind] += cost
		root.scannedCheckedBytes += cost
		return true
	}
	if hotChildBody(folder, kind, entry) {
		return false // a hot child body is not kept: the validation entry is what the next walk uses
	}
	if sameIdentity && validated {
		return true // never drop another walk's validation entry for unchanged bytes
	}
	root.dropScannedLocked(key)
	cost := scanCost(entry)
	root.initScanMapsLocked()
	kindUsed, kindLimit := root.scannedKindBytes[kind], int64(scanKindBytes)
	if kind == TrackedChildKind { // the child kind's reserve is inside its bound too, so archived child bodies cannot starve validation
		kindUsed, kindLimit = kindUsed-root.scannedCheckedBytes, kindLimit-scanCheckedReserve
	}
	if cost > scanEntryBytes || kindUsed+cost > kindLimit || root.scannedBytes-root.scannedCheckedBytes+cost > scanBodyBytes {
		return false
	}
	root.scanReads++
	entry.ReadSeq = root.scanReads
	root.scanned[key] = scannedEnvelope{size: info.Size(), modTime: info.ModTime(), entry: *entry, kind: kind, cost: cost}
	root.scannedBytes += cost
	root.scannedKindBytes[kind] += cost
	return true
}

// hotChildBody reports whether this scan read the body of an active child assignment: the file is in the
// child kind's active folder and holds a child job (kind is the folder's kind). Child bodies are what the
// roster used to keep whole; a validation entry replaces them.
func hotChildBody(folder, kind string, entry *RetainedEntry) bool {
	return !homeArchived(folder) && kind == TrackedChildKind && entry.Job.Kind == kind
}

// pruneScannedLocked drops entries for files of the folders a complete listing read (homes) that it no longer has.
func (root *rootAuthority) pruneScannedLocked(listed map[string]struct{}, homes []string) {
	read := make(map[string]bool, len(homes))
	for _, home := range homes {
		read[home] = true
	}
	for key := range root.scanned {
		if _, ok := listed[key]; !ok && read[key[:strings.LastIndexByte(key, '/')]] {
			root.dropScannedLocked(key)
		}
	}
}
