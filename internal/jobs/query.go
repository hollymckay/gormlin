package jobs

import (
	"context"
	"time"

	"github.com/jeffpierce/gormlin/internal/jobfiles"
	"github.com/jeffpierce/gormlin/internal/seam"
)

// List pages one principal's jobs, newest first: the jobs folder and the archived command jobs (a job the storage
// sweep archived is still a job the person ran). Every page takes the same path (index_page.go): a row carries the
// key a page scopes and orders by, and where its body comes from, and only the rows a page shows have their bodies
// materialized. A full index answers without decoding a body for it (indexedKeys); a first page served before the
// index exists reads the newest files (allForPage); a page that continues from a cursor waits for the index, as it
// always has. The archived command jobs come from memory only (pageArchive): a click on the Jobs panel never waits
// for the archive to be read. Until the background warm-up has read them all, the list lacks the unread ones.
func (s *Store) List(ctx context.Context, query seam.JobListQuery) (page seam.JobList, err error) {
	limit := query.Limit
	if limit == 0 {
		limit = 50
	}
	if limit < 1 || limit > 100 {
		return seam.JobList{}, jobErr(seam.CodeJobInvalid, "job list limit is outside the bounded range")
	}
	if query.State != "" && query.State != seam.JobListUnfinished {
		return seam.JobList{}, jobErr(seam.CodeJobInvalid, "job list state must be empty or unfinished")
	}
	unfinished := query.State == seam.JobListUnfinished
	started := time.Now()
	var lockWait, scan time.Duration
	var decoded, candidates int
	var source string
	defer func() {
		fields := []any{"module", "jobs", "limit", limit, "state", query.State, "source", source, "cursor", query.BeforeJobID, "decoded", decoded, "candidates", candidates,
			"rows", len(page.Jobs), "has_more", page.NextCursor != "", "lock_wait_ms", lockWait.Milliseconds(),
			"scan_ms", scan.Milliseconds(), "elapsed_ms", time.Since(started).Milliseconds()}
		if err != nil {
			s.log.Debug("command jobs list read failed", append(fields, "cause", err)...)
			return
		}
		s.log.Debug("command jobs list read", fields...)
	}()
	s.mu.Lock()
	scanStarted := time.Now()
	lockWait = scanStarted.Sub(started)
	// unfinished reads only the jobs that have not ended (the active set, each by id) and never the archive: a
	// finished job is the only kind that is archived, so the answer is the same however many jobs are retained.
	// Every other page names its rows by key: from the full index when it exists, from the newest files for a
	// first page served before it does, and from the index (waiting for it, as before) for a page that continues
	// from a cursor. The bodies stay in the files until listPage materializes the rows it shows.
	var all []body
	var hot []hotPageRow
	switch {
	case unfinished:
		source = "unfinished"
		all, err = s.activeBodies()
	case query.BeforeJobID != "":
		source = "cursor"
		var snaps []*jobfiles.JobSnapshot
		if snaps, err = s.jobs.ListSnapshots(Kind); err != nil {
			err = storeErr("list job files", err)
		} else {
			hot, decoded = s.indexedKeys(snaps)
		}
	default:
		source = "fast"
		var snaps []*jobfiles.JobSnapshot
		var indexed bool
		switch snaps, indexed, err = s.jobs.IndexedSnapshots(Kind); {
		case err != nil:
			err = storeErr("list job files", err)
		case indexed:
			source = "index"
			hot, decoded = s.indexedKeys(snaps)
		default:
			// No index yet: this first page is read newest-first exactly as before, and the
			// keys filled from an earlier index version are dropped with it. Its own errors
			// are already typed and are returned as they are.
			s.pageKeys = nil
			all, err = s.allForPage(limit)
		}
	}
	scan = time.Since(scanStarted)
	s.mu.Unlock()
	if err != nil {
		return seam.JobList{}, err
	}
	// The indexed rows are this call's own slice (indexedKeys builds it fresh), so the page works on
	// it in place; only a list of decoded bodies needs a slice made for it.
	rows := hot
	if rows == nil {
		rows = make([]hotPageRow, 0, len(all))
	}
	for i := range all {
		if unfinished && all[i].Record.State == seam.JobTerminal {
			continue
		}
		// The body was decoded for this call, so the row points into this call's slice.
		rows = append(rows, hotPageRow{key: recordKey(&all[i].Record), record: &all[i].Record})
	}
	decoded += len(all)
	page, candidates, materialized, err := s.listPage(ctx, query, limit, rows)
	decoded += materialized
	if err != nil {
		return seam.JobList{}, err
	}
	return page, nil
}

// Active reads the jobs whose record is not terminal and makes them the active
// set. It is the startup recovery scan, so it runs before any admission of this
// process; it reads only the unfinished jobs (activeBodies), not the folder.
func (s *Store) Active(context.Context) ([]seam.JobRecord, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	all, err := s.activeBodies()
	if err != nil {
		return nil, err
	}
	s.active = map[seam.JobTarget]struct{}{}
	jobs := make([]seam.JobRecord, 0)
	for _, b := range all {
		if b.Record.State != seam.JobTerminal {
			jobs = append(jobs, b.Record)
			s.active[b.Record.JobTarget] = struct{}{}
		}
	}
	return jobs, nil
}

// JobsForRun is in run_index.go.
