package conversation

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/jeffpierce/gormlin/internal/jobfiles"
	"github.com/jeffpierce/gormlin/internal/seam"
)

// workerRosterOrigins joins the live roster with retained assignments and
// refuses the page only for damaged retained evidence. Exact pending captures
// may use their loaded immutable admission as an unavailable row; all
// unrelated damaged evidence is fatal. Assignments being written while the
// list is read (agents at work) are not damage: the roster shows what the
// process holds, and a change during the read is shown by the next read.
//
// A walk's first page checks the whole retained inventory and the walk's later
// pages use that check (worker_roster_walk.go). The check costs what changed:
// the jobs home opens only files that changed since a scan last read them, and
// a child body already checked at that same read is not decoded again. The
// active assignment envelopes the scan saw are returned for the rows; when the
// home changed during the scan none are returned and each row reads its own.
func (s *Store) workerRosterOrigins(ctx context.Context, trace *rosterTrace) ([]childOriginRecord, map[seam.OpaqueID]jobfiles.Job, error) {
	if s == nil || s.homes == nil || s.homes.Jobs == nil {
		return nil, nil, fmt.Errorf("worker assignment storage is unavailable")
	}
	root, err := s.childCapturePendingRoot()
	if err != nil {
		return nil, nil, err
	}
	started := time.Now()
	origins, err := s.childOriginList()
	trace.listed = time.Since(started)
	if err != nil {
		return nil, nil, err
	}
	known := make(map[seam.OpaqueID]bool, len(origins))
	for _, rec := range origins {
		known[rec.Admission.WorkOriginID] = true
	}
	// checked is this walk's immutable snapshot of the child bodies it already
	// holds. The scan takes it as a pure predicate and, for an entry whose file
	// it does not read again, returns the same nonzero ReadSeq with no Body: the
	// roster already decoded that body at that read. Every other entry (a first
	// read, a changed file, any problem) is visited with its Body, so a body is
	// never trusted that the store did not validate at the read it reports.
	checked := s.rosterChecks.snapshot()
	next := make(map[seam.OpaqueID]rosterCheckedChild, len(checked))
	envelopes := make(map[seam.OpaqueID]jobfiles.Job, len(origins))
	started = time.Now()
	// The roster shows only active assignments, so it reads the active home only. Scanning the archive too
	// (10,826 files on Jeff's install) opened every archived job only to drop it below, fought the boot-time
	// archived-jobs warm-up for the store lock, and made the first roster read take 96 s on 0.1.542
	// (board.read.failed source=roster at every boot). An archived file is named, not opened.
	stamp, counts, err := s.homes.Jobs.ScanCheckedChildren(ctx, func(id string, readSeq uint64) bool {
		return readSeq != 0 && checked[seam.OpaqueID(id)].seq == readSeq
	}, func(entry jobfiles.RetainedEntry) error {
		id := seam.OpaqueID(entry.ID)
		isPending := known[id] && checkPendingChildCaptureOrigin(root, id) != nil
		if entry.Problem != "" {
			if entry.Problem == jobfiles.RetainedUnreadable && isPending {
				return nil
			}
			return fmt.Errorf("retained jobs inventory is incomplete (%s)", entry.Problem)
		}
		if isPending && entry.Job.Kind != childJobKind {
			return fmt.Errorf("pending worker assignment %s has a conflicting retained kind", entry.ID)
		}
		if isPending {
			return nil
		}
		if entry.Archived || entry.Job.Kind != childJobKind {
			return nil
		}
		row := checked[id]
		if entry.ReadSeq == 0 || row.seq != entry.ReadSeq {
			var retained childOriginRecord
			if json.Unmarshal(entry.Job.Body, &retained) != nil || retained.Admission.WorkOriginID == "" || string(retained.Admission.WorkOriginID) != entry.ID {
				return fmt.Errorf("worker assignment %s is unreadable or has a conflicting origin", entry.ID)
			}
			row = rosterCheckedChild{seq: entry.ReadSeq, row: rosterProjection(retained)}
			trace.decoded++
		} else {
			trace.kept++
		}
		if entry.ReadSeq != 0 {
			next[id] = row
		}
		if !known[id] {
			origins = append(origins, row.row)
		}
		envelope := entry.Job
		envelope.Body = nil
		envelopes[id] = envelope
		return nil
	})
	trace.scan, trace.stamp, trace.scanned = counts, stamp, time.Since(started)
	if err != nil {
		return nil, nil, fmt.Errorf("read retained worker assignments: %w", err)
	}
	// A failed or partial scan certifies nothing, and neither does one whose
	// walk was cancelled: only a scan that ran to its end under a live context
	// publishes what it checked. The caller reads its context error from the
	// rows it would have shown, not from a snapshot taken after it stopped.
	if err := ctx.Err(); err != nil {
		return nil, nil, err
	}
	sortChildOrigins(origins)
	s.rosterChecks.replace(next)
	return origins, envelopes, nil
}
