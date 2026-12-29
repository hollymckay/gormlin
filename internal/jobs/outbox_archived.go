package jobs

import (
	"context"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jeffpierce/gormlin/internal/jobfiles"
	"github.com/jeffpierce/gormlin/internal/seam"
)

// archivedQuiet caches archive records for the Jobs panel and DAG evidence.
type archivedQuiet struct {
	mu      sync.Mutex
	records map[string]commandRow
	foreign map[string]struct{}
	bad     map[string]time.Time // archived files that could not be read, and when: not opened again for archivedRetryAfter
	fill    sync.Mutex           // one caller at a time reads what the cache lacks; the next finds it warm
	warmMu  sync.Mutex
	rerun   context.Context
	warming atomic.Bool // a WarmArchived run is in progress
}

// archivedRetryAfter is how long a file that could not be read is left alone before it is tried again.
const archivedRetryAfter = 10 * time.Minute

// readArchived reads one archived envelope for its kind and, for a command job, its body; it remembers what it
// found. ok is false for a job that is gone or was restored since it was listed, and for one that cannot be read
// (logged with its cause).
func (s *Store) readArchived(id string) (b body, command, ok bool) {
	file, archived, hasBody, err := s.jobs.ReadRetainedKind(id, Kind)
	if err != nil || !archived {
		if err != nil && !jobfiles.IsMissing(err) {
			s.archivedUnreadable(id, err)
		}
		return body{}, false, false
	}
	if file.Kind != Kind {
		s.archived.mu.Lock()
		if s.archived.foreign == nil {
			s.archived.foreign = map[string]struct{}{}
		}
		s.archived.foreign[id] = struct{}{}
		s.archived.mu.Unlock()
		return body{}, false, true
	}
	if !hasBody {
		return body{}, true, false // not reachable for the kind asked for; a body that was not read is never decoded
	}
	b, err = decodeBody(file, seam.JobTarget{})
	if err != nil {
		s.archivedUnreadable(id, err)
		return body{}, true, false
	}
	s.archived.mu.Lock()
	if s.archived.records == nil {
		s.archived.records = map[string]commandRow{}
	}
	s.archived.records[id] = commandHeader(b)
	s.archived.mu.Unlock()
	s.runs.add(b.Record)
	return b, true, true
}

// archivedUnreadable logs one archived file that cannot be read and leaves it alone for archivedRetryAfter, so a
// damaged file is not opened and logged by every pass.
func (s *Store) archivedUnreadable(id string, err error) {
	s.archived.mu.Lock()
	if s.archived.bad == nil {
		s.archived.bad = map[string]time.Time{}
	}
	s.archived.bad[id] = time.Now()
	s.archived.mu.Unlock()
	s.log.Warn("archived job result unreadable", "module", "jobs", "job_id", id, "cause", err.Error(), "effect", "left unread for "+archivedRetryAfter.String()+", then tried again")
}

// forgetArchived drops what was remembered of one archived job that was deleted.
func (s *Store) forgetArchived(id string) {
	s.archived.mu.Lock()
	delete(s.archived.records, id)
	delete(s.archived.foreign, id)
	delete(s.archived.bad, id)
	s.archived.mu.Unlock()
}

// forgetArchivedExcept drops what was remembered of an archived job that is no longer there (deleted or restored):
// it is read afresh if it ever comes back.
func (s *Store) forgetArchivedExcept(present map[string]struct{}) {
	s.archived.mu.Lock()
	defer s.archived.mu.Unlock()
	for id := range s.archived.records {
		if _, still := present[id]; !still {
			delete(s.archived.records, id)
		}
	}
	for id := range s.archived.foreign {
		if _, still := present[id]; !still {
			delete(s.archived.foreign, id)
		}
	}
	for id := range s.archived.bad {
		if _, still := present[id]; !still {
			delete(s.archived.bad, id)
		}
	}
}
