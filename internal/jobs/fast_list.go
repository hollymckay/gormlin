package jobs

import (
	"time"

	"github.com/jeffpierce/gormlin/internal/jobfiles"
)

// allForPage is s.all() for a job list page that starts at the newest job. It must not wait for the full jobs
// index: at the 2026-11-24 16:32 boot that index took 7.7 s and the first jobs.list (and the Jobs panel) waited
// with it. The first page needs the newest jobs only, so jobfiles reads the unfinished jobs from its saved set and
// the newest files by modification time (ListNewestFast) and stops once no unread file can be newer than the last
// job the page needs. A page is `limit` jobs and one more to tell whether another follows, merged with the archived
// jobs read so far, so at most limit+1 hot jobs can appear on it; twice that is read, which also covers a few jobs
// of another host or machine that the query then leaves out. A page that continues from a cursor needs jobs older
// than any window, so the caller reads it from the full index (ListSnapshots) and does not come here.
//
// When the answer did not come from the index, one check is registered to run right after the index is built (boot
// builds it in the background): it logs what the index held that the page did not read (the older jobs), then tells
// the Jobs views to read again.
func (s *Store) allForPage(limit int) ([]body, error) {
	started := time.Now()
	fast, err := s.jobs.ListNewestFast(Kind, 2*limit+1)
	if err != nil {
		return nil, storeErr("list job files", err)
	}
	bodies := s.decodeAll(fast.Jobs)
	if fast.Source != "index" {
		s.log.Info("command jobs list read without the full index", "module", "jobs", "source", fast.Source, "rows", len(bodies),
			"complete", fast.Complete, "limit", limit, "folder_files", fast.Listed, "opened", fast.Opened, "elapsed_ms", time.Since(started).Milliseconds(),
			"effect", "the first page is exact; the full index is read in the background")
		s.confirmFastList(fast.Jobs)
	}
	return bodies, nil
}

// confirmFastList registers at most one check for after the full index is built, for a list served without it.
func (s *Store) confirmFastList(served []jobfiles.Job) {
	if !s.confirming.CompareAndSwap(false, true) {
		return
	}
	ids := make(map[string]struct{}, len(served))
	for _, job := range served {
		ids[job.ID] = struct{}{}
	}
	registered := time.Now()
	s.jobs.AfterIndexBuilt(func() {
		defer s.confirming.Store(false)
		older, indexed, err := s.jobs.ConfirmAgainstIndex(Kind, ids)
		if err != nil {
			s.log.Warn("command jobs list could not be confirmed against the index", "module", "jobs", "rows_served", len(ids), "cause", err.Error(),
				"effect", "pages that continue past the first read the index when they run")
			return
		}
		s.log.Info("command jobs list confirmed against the index", "module", "jobs", "rows_served", len(ids), "index_jobs", indexed,
			"older_jobs_not_read", len(older), "wait_ms", time.Since(registered).Milliseconds(),
			"effect", "the first page was exact; Jobs views were told to read again so they can page into the older jobs")
		s.jobs.SidecarChanged(Kind)
	})
}
