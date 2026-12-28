package jobs

import (
	"context"
	"time"

	"github.com/jeffpierce/gormlin/internal/seam"
)

// archivedRecords returns the record of every archived command job, reading each one this process has not read yet
// (outbox_archived.go keeps what it found). It is for callers that may wait: the one fill of the jobs-by-run index
// (buildRunIndex) and the background warm-up (WarmArchived). The job list never calls it (archivedCached). It takes no Store lock while
// it reads: callers merge it with the hot jobs they already hold, and a job that moved between the two reads
// appears in both, never in neither (the hot list is read first), so callers drop duplicates by job id.
func (s *Store) archivedRecords(ctx context.Context) (records []seam.JobRecord, read int, err error) {
	ids, err := s.jobs.ArchivedIDs(ctx, Kind)
	if err != nil {
		return nil, 0, storeErr("list archived job files", err)
	}
	if len(ids) == 0 {
		// The usual case since finished command jobs are deleted instead of archived (gormlin:199): one directory
		// listing, no fill lock to wait behind, and whatever was remembered of jobs that are gone is dropped.
		s.forgetArchivedExcept(nil)
		return nil, 0, nil
	}
	s.archived.fill.Lock()
	defer s.archived.fill.Unlock()
	present := make(map[string]struct{}, len(ids))
	out := make([]seam.JobRecord, 0, len(ids))
	for _, id := range ids {
		if err := ctx.Err(); err != nil {
			return nil, read, err
		}
		present[id] = struct{}{}
		record, known, skip := s.archivedKnown(id)
		if skip {
			continue
		}
		if !known {
			if _, command, ok := s.readArchived(id); !ok || !command {
				continue
			}
			read++
			record, known, _ = s.archivedKnown(id)
		}
		if known {
			out = append(out, record)
		}
	}
	s.forgetArchivedExcept(present)
	if read > 0 {
		s.log.Debug("archived command jobs read for the job list", "module", "jobs", "archived", len(ids), "read", read, "command_jobs", len(out))
	}
	return out, read, nil
}

// archivedKnown is what is remembered of one archived id: its record if it is a command job already read, and skip
// if it is known to be another kind or recently unreadable (so there is nothing to read for it).
func (s *Store) archivedKnown(id string) (record seam.JobRecord, known, skip bool) {
	s.archived.mu.Lock()
	defer s.archived.mu.Unlock()
	if _, foreign := s.archived.foreign[id]; foreign {
		return record, false, true
	}
	if at, bad := s.archived.bad[id]; bad && time.Since(at) < archivedRetryAfter {
		return record, false, true
	}
	record, known = s.archived.records[id]
	return record, known, false
}

// archivedCached is the archived command jobs this process has already read and that are still in the archive. It
// lists the archive by name and opens no file and takes no lock a reader could wait on, so a click on the Jobs
// panel never pays for the archive. unread counts archived jobs not read yet; a caller that sees any starts the
// background warm-up, and the list is complete once it finishes.
func (s *Store) archivedCached(ctx context.Context) (records []seam.JobRecord, unread int, err error) {
	ids, err := s.jobs.ArchivedIDs(ctx, Kind)
	if err != nil {
		return nil, 0, storeErr("list archived job files", err)
	}
	records = make([]seam.JobRecord, 0, len(ids))
	for _, id := range ids {
		record, known, skip := s.archivedKnown(id)
		switch {
		case skip:
		case known:
			records = append(records, record)
		default:
			unread++
		}
	}
	return records, unread, nil
}

// WarmArchived reads the archived command jobs this process has not read yet, so the job list and DAG run evidence
// find them in memory. Composition runs it in the background after boot has published; the job list starts it when
// it finds unread archived jobs. One warm-up runs at a time, and it logs one INFO when it read anything.
func (s *Store) WarmArchived(ctx context.Context) {
	for {
		s.archived.warmMu.Lock()
		if s.archived.warming.Load() {
			s.archived.rerun = ctx
			s.archived.warmMu.Unlock()
			return
		}
		s.archived.warming.Store(true)
		s.archived.warmMu.Unlock()
		read := s.warmArchivedOnce(ctx)
		s.archived.warmMu.Lock()
		s.archived.warming.Store(false)
		ctx = s.archived.rerun
		s.archived.rerun = nil
		s.archived.warmMu.Unlock()
		if read > 0 {
			s.jobs.SidecarChanged(Kind)
		}
		if ctx == nil {
			return
		}
	}
}

func (s *Store) warmArchivedOnce(ctx context.Context) int {
	start := time.Now()
	records, read, err := s.archivedRecords(ctx)
	switch {
	case err != nil:
		s.log.Warn("archived command jobs could not be indexed", "module", "jobs", "read", read, "cause", err.Error(),
			"effect", "the job list shows the archived jobs read so far; the next job list tries again")
	case read > 0:
		s.log.Info("archived command jobs indexed", "module", "jobs", "receipt", true, "read", read, "command_jobs", len(records), "elapsed_ms", time.Since(start).Milliseconds())
	}
	return read
}

// pageArchive is the archived command jobs the job list pages over. It returns them as their own list, for the
// caller to dedup against the hot jobs before scoping, and never waits for a read; if some archived jobs are unread
// it starts the warm-up in the background.
func (s *Store) pageArchive(ctx context.Context) ([]seam.JobRecord, error) {
	archived, unread, err := s.archivedCached(ctx)
	if err != nil {
		return nil, err
	}
	if unread > 0 {
		s.log.Debug("job list is missing archived command jobs not read yet", "module", "jobs", "unread", unread, "shown", len(archived), "effect", "reading them in the background; the next list has them")
		go s.WarmArchived(context.Background())
	}
	return archived, nil
}
