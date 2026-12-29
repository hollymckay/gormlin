package jobs

import (
	"context"
	"time"

	"github.com/jeffpierce/gormlin/internal/jobfiles"
	"github.com/jeffpierce/gormlin/internal/seam"
)

// List pages one principal's jobs, newest first: the jobs folder and the archived command jobs (a job the storage
// sweep archived is still a job the person ran). Every page takes the same path (index_page.go): a row carries the
// key a page scopes and orders by. Before the command index is ready, unfinished pages reuse the records read
// from the saved active set. Otherwise only the selected rows are opened. Archived keys come from the warm-up.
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
	source = "index"
	var snaps []*jobfiles.JobSnapshot
	var active []body
	if unfinished {
		var indexed bool
		snaps, indexed, err = s.jobs.IndexedSnapshots(Kind)
		if err == nil && !indexed {
			source = "unfinished"
			active, err = s.activeBodies()
		}
	} else {
		snaps, err = s.jobs.ListSnapshots(Kind)
	}
	scan = time.Since(scanStarted)
	s.mu.Unlock()
	if err != nil {
		return seam.JobList{}, storeErr("list job files", err)
	}
	rows := make([]pageRow, 0, len(snaps)+len(active))
	for _, snap := range snaps {
		if row, ok := s.commandSnapshot(snap); ok && (!unfinished || !row.terminal) {
			rows = append(rows, pageRow{pageKey: row.key})
		}
	}
	decoded = len(active)
	for i := range active {
		r := &active[i].Record
		if r.State != seam.JobTerminal {
			rows = append(rows, pageRow{pageKey: recordKey(r), record: r})
		}
	}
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
