package jobs

import (
	"context"
	"sort"
	"time"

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

// pageBefore orders keys newest first by CreatedAt, then by JobID descending:
// the order a job list has always answered in and the order its cursor walks.
func pageBefore(a, b pageKey) bool {
	if !a.created.Equal(b.created) {
		return a.created.After(b.created)
	}
	return a.id > b.id
}

// Only a cold unfinished list has already read the record for this call.
type pageRow struct {
	pageKey
	record *seam.JobRecord
}

func (s *Store) listPage(ctx context.Context, query seam.JobListQuery, limit int, hot []pageRow) (page seam.JobList, candidates, decoded int, err error) {
	var archived []commandRow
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
			have[row.id] = struct{}{}
		}
	}
	inScope := func(key pageKey) bool {
		return (query.HostID != "" && key.host == query.HostID) || (query.OwnerMachineID != "" && key.machine == query.OwnerMachineID)
	}
	scoped := hot[:0]
	for _, row := range hot {
		if inScope(row.pageKey) {
			scoped = append(scoped, row)
		}
	}
	for i := range archived {
		key := archived[i].key
		if _, dup := have[key.id]; !dup && inScope(key) {
			scoped = append(scoped, pageRow{pageKey: key})
		}
	}
	candidates = len(scoped)
	sort.Slice(scoped, func(i, j int) bool { return pageBefore(scoped[i].pageKey, scoped[j].pageKey) })
	if query.BeforeJobID != "" {
		at := -1
		for i := range scoped {
			if scoped[i].id == query.BeforeJobID {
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
		page.NextCursor = scoped[limit-1].id
	}
	page.Jobs = make([]seam.JobRecord, 0, len(scoped))
	for _, row := range scoped {
		if row.record != nil {
			page.Jobs = append(page.Jobs, *row.record)
			continue
		}
		// A delete or replacement can land between selecting the keys and
		// reading the files. Keep the cursor on the last selected key.
		job, _, readErr := s.jobs.ReadRetained(string(row.id))
		if jobfiles.IsMissing(readErr) {
			continue
		}
		if readErr != nil {
			return seam.JobList{}, candidates, decoded, storeErr("read job page row", readErr)
		}
		b, decodeErr := decodeBody(job, seam.JobTarget{JobID: row.id})
		decoded++
		if decodeErr != nil {
			s.log.Error("command job page row did not decode after its key was filled", "module", "jobs", "job_id", row.id, "error", decodeErr.Error(),
				"decision", "fail the page", "effect", "the list read fails rather than skip a row its cursor would pass")
			return seam.JobList{}, candidates, decoded, storeErr("read job page row", decodeErr)
		}
		if !inScope(recordKey(&b.Record)) || (query.State == seam.JobListUnfinished && b.Record.State == seam.JobTerminal) {
			continue
		}
		page.Jobs = append(page.Jobs, b.Record)
	}
	if len(page.Jobs) == 0 {
		page.Jobs = []seam.JobRecord{}
	}
	return page, candidates, decoded, nil
}
