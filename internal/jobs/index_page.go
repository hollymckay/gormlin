package jobs

import (
	"context"
	"sort"
	"time"
	"weak"

	"github.com/jeffpierce/gormlin/internal/jobfiles"
	"github.com/jeffpierce/gormlin/internal/seam"
)

// pageKey is everything a job list page needs from a job to scope and order
// it: the pagination identity (JobID), the newest-first key (CreatedAt), the
// two scopes a list may ask for (producer host, owner machine) and nothing
// else. The 2026-12-27 profile of a 180 s boot showed the page path decoding
// and cloning every command body (13.3 GiB allocated) to answer at most 101
// rows; a key keeps that cost off the bodies. It is filled from the record,
// never from the envelope: the record's own CreatedAt is what a page orders
// by, so a file whose envelope and record disagree pages by the record.
type pageKey struct {
	id      seam.OpaqueID
	host    seam.OpaqueID
	machine string
	created time.Time
}

func recordKey(r *seam.JobRecord) pageKey {
	return pageKey{id: r.JobID, host: r.Producer.HostID, machine: r.Owner.MachineID, created: r.CreatedAt}
}

// hotPageRow is one candidate row: its key, and where its body comes from. An
// indexed listing holds the immutable snapshot and decodes only the rows that
// reach the page; every other listing already holds a decoded record for this
// call (a body or an archived record detached for it) and points at that.
type hotPageRow struct {
	key      pageKey
	snapshot *jobfiles.JobSnapshot
	record   *seam.JobRecord
}

// pageBefore orders keys newest first by CreatedAt, then by JobID descending:
// the order a job list has always answered in and the order its cursor walks.
func pageBefore(a, b pageKey) bool {
	if !a.created.Equal(b.created) {
		return a.created.After(b.created)
	}
	return a.id > b.id
}

// indexedKeys turns an indexed listing into page rows without materializing
// extra bodies. The caller holds s.mu. A snapshot's key is filled from a full
// decodeBody the first time this process pages that snapshot version and is
// then remembered by weak pointer identity: a later page of the same index
// reuses the key, an index that replaced a job hands back a new pointer and
// pays one decode, and nothing kept here holds a job's bytes alive between
// requests. A snapshot that does not decode is skipped once with the same
// skip line every other reader prints, and its version is remembered as
// unreadable (the empty id sentinel) so paging does not decode it again. decoded counts every miss, readable or
// not.
func (s *Store) indexedKeys(snaps []*jobfiles.JobSnapshot) (rows []hotPageRow, decoded int) {
	keys := make(map[weak.Pointer[jobfiles.JobSnapshot]]pageKey, len(snaps))
	rows = make([]hotPageRow, 0, len(snaps))
	for _, snap := range snaps {
		if snap == nil {
			continue
		}
		wk := weak.Make(snap)
		if key, cached := s.pageKeys[wk]; cached {
			keys[wk] = key
			if key.id == "" {
				continue
			}
			rows = append(rows, hotPageRow{key: key, snapshot: snap})
			continue
		}
		job := snap.Job()
		b, err := decodeBody(job, seam.JobTarget{})
		decoded++
		if err != nil {
			s.skipUnreadable(job.ID, err)
			keys[wk] = pageKey{}
			continue
		}
		key := recordKey(&b.Record)
		keys[wk] = key
		rows = append(rows, hotPageRow{key: key, snapshot: snap})
	}
	// Rebuilt, not extended: only the snapshots this listing holds keep a key,
	// so the map is bounded by the last indexed listing and dropped jobs and
	// replaced versions leave nothing behind.
	s.pageKeys = keys
	return rows, decoded
}

// listPage answers one page from rows whose keys are already known: hot rows
// (indexed snapshots, or the decoded bodies of this call) plus the archived
// command jobs read so far. It runs without s.mu.
//
// A job that moves between the two reads appears in both, so an archived copy
// of a hot id is dropped before scoping, hot winning. The scope is the OR of
// host and machine exactly as the one list path has always applied. A cursor
// must name a row of this same scoped set, or the page is CodeJobMissing. Only
// the rows that reach the page have their bodies materialized, so a page never
// pays for the jobs it does not show. candidates counts the scoped rows before
// the cursor; decoded counts the hot snapshot bodies materialized here.
func (s *Store) listPage(ctx context.Context, query seam.JobListQuery, limit int, hot []hotPageRow) (page seam.JobList, candidates, decoded int, err error) {
	var archived []seam.JobRecord
	if query.State != seam.JobListUnfinished {
		// The archive is read from memory only (pageArchive never waits on a
		// file), and an unread one starts the warm-up in the background.
		if archived, err = s.pageArchive(ctx); err != nil {
			return seam.JobList{}, 0, 0, err
		}
	}
	// hot is this call's own slice, so it is filtered in place: the archived rows are
	// dropped when their id is hot (before any scoping) and only the ones in scope are
	// gathered, then added after the in-scope hot rows.
	var have map[seam.OpaqueID]struct{}
	if len(archived) > 0 {
		have = make(map[seam.OpaqueID]struct{}, len(hot))
		for _, row := range hot {
			have[row.key.id] = struct{}{}
		}
	}
	inScope := func(key pageKey) bool {
		return (query.HostID != "" && key.host == query.HostID) || (query.OwnerMachineID != "" && key.machine == query.OwnerMachineID)
	}
	scoped := hot[:0]
	for _, row := range hot {
		if inScope(row.key) {
			scoped = append(scoped, row)
		}
	}
	for i := range archived {
		key := recordKey(&archived[i])
		if _, dup := have[key.id]; !dup && inScope(key) {
			scoped = append(scoped, hotPageRow{key: key, record: &archived[i]})
		}
	}
	candidates = len(scoped)
	sort.Slice(scoped, func(i, j int) bool { return pageBefore(scoped[i].key, scoped[j].key) })
	if query.BeforeJobID != "" {
		at := -1
		for i := range scoped {
			if scoped[i].key.id == query.BeforeJobID {
				at = i
				break
			}
		}
		if at < 0 {
			return seam.JobList{}, candidates, 0, jobErr(seam.CodeJobMissing, "job list cursor was not found")
		}
		scoped = scoped[at+1:]
	}
	page = seam.JobList{}
	if len(scoped) > limit {
		// One row past the page is what tells a caller another page follows.
		scoped = scoped[:limit]
		page.NextCursor = scoped[limit-1].key.id
	}
	page.Jobs = make([]seam.JobRecord, 0, len(scoped))
	for _, row := range scoped {
		if row.record != nil {
			page.Jobs = append(page.Jobs, *row.record)
			continue
		}
		job := row.snapshot.Job()
		b, decodeErr := decodeBody(job, seam.JobTarget{})
		decoded++
		if decodeErr != nil {
			// A snapshot is immutable and was decoded when its key was filled, so this
			// cannot happen. If it does, the page fails: dropping the row would show a
			// page the cursor then steps past, hiding the job.
			s.log.Error("command job page row did not decode after its key was filled", "module", "jobs", "job_id", job.ID, "error", decodeErr.Error(),
				"decision", "fail the page", "effect", "the list read fails rather than skip a row its cursor would pass")
			return seam.JobList{}, candidates, decoded, storeErr("read job page row", decodeErr)
		}
		page.Jobs = append(page.Jobs, b.Record)
	}
	if len(page.Jobs) == 0 {
		page.Jobs = []seam.JobRecord{}
	}
	return page, candidates, decoded, nil
}
