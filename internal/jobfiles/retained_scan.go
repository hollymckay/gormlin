package jobfiles

import (
	"context"
	"errors"
	"time"

	"github.com/jeffpierce/gormlin/internal/seam"
)

// RetainedStamp identifies an envelope and placement snapshot mediated by the
// same live in-process root authority, including its other Store wrappers.
// It is a cache key: it moves on every envelope write, move or delete, and no
// scan, list or create refuses or restarts because it moved.
// It does not detect unmediated external writes or unproven path aliases.
type RetainedStamp struct {
	Epoch    string
	Revision uint64
}

type RetainedProblem string

const (
	RetainedInvalidIdentity RetainedProblem = "invalid_identity"
	RetainedAmbiguous       RetainedProblem = "ambiguous_placement"
	RetainedUnreadable      RetainedProblem = "unreadable"
	RetainedInvalidEnvelope RetainedProblem = "invalid_envelope"
)

// RetainedEntry names one physical entry; ID is empty if its name is invalid.
// Problem and Err are populated instead of Job when the item cannot be read.
// ReadSeq names the read of the file that produced the entry: an entry a later
// scan reports with the same nonzero ReadSeq was not read again and has the
// same bytes. Zero means the entry is not kept between scans.
type RetainedEntry struct {
	ID       string
	Archived bool
	Job      Job
	Problem  RetainedProblem
	Err      error
	ReadSeq  uint64

	headerOnly bool // Job has no Body because the entry is not of the kind the scan asked for

	// validatedOnly marks a reduced entry: of the kind the scan asked for, so its
	// envelope and placement were decoded exactly as a full entry's would be, but
	// its Body was read and validated earlier by this same reader (ReadSeq) and
	// the caller of a checked scan already holds it. Only ScanCheckedChildren
	// visits such an entry, and only with the ReadSeq that read produced; every
	// other scan visits the same file with its Body.
	validatedOnly bool
}

// noteRetainedChangeLocked records a write, move or delete of job id: the
// stamp moves and what scans kept for id is dropped. While a scan is reading
// files outside the lock the change is also remembered (scanChanged), so a
// scan that read id before the change does not keep its older bytes.
func (s *Store) noteRetainedChangeLocked(id, kind string) {
	s.asetBeforeMutationLocked() // every envelope mutation passes here before it touches disk
	if kind == TrackedDAGKind {
		s.dagSummary.generation++ // fence any background projection captured before this write
	}
	s.forgetScannedLocked(id, kind)
	if s.scanReaders > 0 {
		if s.scanChanged == nil {
			s.scanChanged = make(map[string]uint64)
		}
		s.scanSeq++
		s.scanChanged[id] = s.scanSeq
	}
	if s.retainedRevision == ^uint64(0) {
		s.retainedEpoch = string(seam.NewOpaqueID())
		s.retainedRevision = 0
	}
	s.retainedRevision++
}
func (s *Store) RetainedStamp() RetainedStamp {
	finish, err := s.beginUse()
	if err != nil {
		return RetainedStamp{}
	}
	defer finish()
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.retainedEpoch == "" {
		s.retainedEpoch = string(seam.NewOpaqueID())
	}
	return RetainedStamp{Epoch: s.retainedEpoch, Revision: s.retainedRevision}
}

// ScanRetained visits every entry of both homes of every kind. It takes the store lock only
// for each file's raw read and for its cache, never across the scan or a visit,
// validates each physical filename and reports
// unreadable, conflicting, or malformed entries rather than silently skipping
// them. It reports what it visited and never fails because some other job was
// written meanwhile: the stamp it returns is the one at its start, for a
// caller that wants a cache key. A file that was moved or deleted between the
// listing and its read is read from its other home or left out (counts.Moved,
// counts.Gone). Listing is proportional to the retained inventory; an envelope
// is opened only when its file changed since a scan last read it
// (retained_scan_cache.go). Each visited Job owns its Body.
func (s *Store) ScanRetained(ctx context.Context, visit func(RetainedEntry) error) (RetainedStamp, error) {
	stamp, _, err := s.ScanRetainedKind(ctx, "", visit)
	return stamp, err
}

// ScanRetainedKind is ScanRetained over one kind's two folders ("" for every kind): a listing of one kind reads
// that kind's folders and nothing else. A file in the kind's folder that holds a job of another kind (it was put
// there by hand) is visited with its envelope fields only, read as far as them. It also reports what the scan opened.
func (s *Store) ScanRetainedKind(ctx context.Context, kind string, visit func(RetainedEntry) error) (RetainedStamp, RetainedScanCounts, error) {
	return s.scanRetained(ctx, kind, true, nil, visit)
}

// ScanRetainedHot is ScanRetainedKind over the kind's active folder only. Its archive folder is listed (so a job
// present in both is still reported as ambiguous) and counted in counts.ArchivedSkipped, but none of its
// envelopes is opened or decoded and none is visited. For a boot-time reader that bounds what the hot
// directory holds and must not pay for what the storage sweep has moved out of it.
func (s *Store) ScanRetainedHot(ctx context.Context, kind string, visit func(RetainedEntry) error) (RetainedStamp, RetainedScanCounts, error) {
	return s.scanRetained(ctx, kind, false, nil, visit)
}

// ScanCheckedChildren is ScanRetainedHot over a child assignment's own folder
// for a caller that can testify which children it already holds: checked is a
// pure predicate on a snapshot the caller keeps (it takes no lock, reads no
// file and never waits), and a true answer for id and the ReadSeq the scan
// reports means the caller holds the body that read decoded. A child the scan
// keeps from an earlier read is visited without its Body and with validatedOnly
// set, and only when checked(id, ReadSeq) is true for that same nonzero ReadSeq;
// anything else - a first read, any other kind, every problem - is visited
// exactly as ScanRetainedHot visits it. The archive folder is listed but not
// opened, as there. A failed or partial scan certifies nothing, so its caller
// must publish only after it returns nil.
func (s *Store) ScanCheckedChildren(ctx context.Context, checked func(id string, readSeq uint64) bool, visit func(RetainedEntry) error) (RetainedStamp, RetainedScanCounts, error) {
	if checked == nil || visit == nil {
		return RetainedStamp{}, RetainedScanCounts{}, errors.New("checked retained scan requires a check and a visitor")
	}
	return s.scanRetained(ctx, TrackedChildKind, false, checked, visit)
}

func (s *Store) scanRetained(ctx context.Context, kind string, withArchive bool, checked func(id string, readSeq uint64) bool, visit func(RetainedEntry) error) (RetainedStamp, RetainedScanCounts, error) {
	var counts RetainedScanCounts
	scanStarted := time.Now()
	if ctx == nil || visit == nil {
		return RetainedStamp{}, counts, errors.New("retained scan requires a context and visitor")
	}
	finish, err := s.beginUse()
	if err != nil {
		return RetainedStamp{}, counts, err
	}
	defer finish()
	start := s.RetainedStamp()
	s.scanBegin()
	defer s.scanEnd()
	listing, err := s.listRetained(ctx, kind)
	if err != nil {
		return start, counts, err
	}
	if err = s.visitRetained(ctx, listing, kind, withArchive, checked, visit, &counts); err != nil {
		return start, counts, err
	}
	if err := ctx.Err(); err != nil {
		return start, counts, err
	}
	counts.StampMoved = s.RetainedStamp() != start
	s.mu.Lock()
	cacheEntries, cacheBytes := s.scanCacheSizeLocked()
	s.mu.Unlock()
	s.log.Debug("retained jobs scan", "module", "jobs", "kind", kind, "folders", len(listing.folders), "archive", withArchive, "checked", checked != nil, "caller", callerOutsideJobfiles(), "listed", counts.Listed, "read", counts.Read,
		"kept", counts.Kept, "not_kept", counts.NotKept, "cache_entries", cacheEntries, "cache_bytes", cacheBytes, "archived_skipped", counts.ArchivedSkipped, "lock_held_ms", counts.LockHeld.Milliseconds(), "elapsed_ms", time.Since(scanStarted).Milliseconds())
	if counts.Moved != 0 || counts.Gone != 0 {
		s.log.Info("retained jobs scan: files moved or deleted while it ran", "module", "jobs", "kind", kind, "listed", counts.Listed,
			"moved", counts.Moved, "gone", counts.Gone, "effect", "moved files were read from their new home, deleted ones left out; the scan is complete as of now")
	}
	return start, counts, nil
}

// scanBegin and scanEnd bracket one scan so that a write landing between a file's
// read and the storing of what was read is remembered (noteRetainedChangeLocked).
func (s *Store) scanBegin() {
	s.mu.Lock()
	s.scanReaders++
	s.mu.Unlock()
}

func (s *Store) scanEnd() {
	s.mu.Lock()
	s.scanReaders--
	if s.scanReaders == 0 {
		s.scanChanged = nil
	}
	s.mu.Unlock()
}
