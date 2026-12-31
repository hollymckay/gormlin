package jobs

import (
	"sort"

	"github.com/jeffpierce/gormlin/internal/jobfiles"
	"github.com/jeffpierce/gormlin/internal/seam"
)

// decodeAll decodes command job files into bodies, oldest first. A file that
// cannot be decoded is logged once per cause and skipped.
func (s *Store) decodeAll(files []jobfiles.Job) []body {
	out := make([]body, 0, len(files))
	for _, job := range files {
		b, err := decodeBody(job, seam.JobTarget{})
		if err != nil {
			s.skipUnreadable(job.ID, err)
			continue
		}
		out = append(out, b)
	}
	sort.SliceStable(out, func(i, j int) bool {
		a, b := out[i].Record, out[j].Record
		if !a.CreatedAt.Equal(b.CreatedAt) {
			return a.CreatedAt.Before(b.CreatedAt)
		}
		return a.JobID < b.JobID
	})
	return out
}

func (s *Store) skipUnreadable(id string, err error) {
	if prior, seen := s.skipped.Swap(id, err.Error()); seen && prior == err.Error() {
		s.log.Debug("command job file still skipped", "job_id", id, "error", err.Error())
		return
	}
	s.log.Error("command job file skipped", "job_id", id, "decision", "skip", "error", err.Error(), "effect", "job hidden from Jobs until the file is fixed")
}

// activeBodies reads the process recovery set oldest first. Unlike an
// interrupted child, an interrupted command is terminal (jobFromBody), even
// if it still owes a result. Never open it for process recovery.
func (s *Store) activeBodies() ([]body, error) {
	envelopes, err := s.jobs.ListActiveEnvelopes(Kind)
	if err != nil {
		return nil, storeErr("list active job files", err)
	}
	var files []jobfiles.Job
	for _, envelope := range envelopes {
		if envelope.State == jobfiles.StateInterrupted {
			continue
		}
		job, err := s.jobs.Read(envelope.ID)
		switch {
		case jobfiles.IsMissing(err): // deleted or moved since the listing
		case err != nil:
			s.skipUnreadable(envelope.ID, err)
		default:
			files = append(files, job)
		}
	}
	return s.decodeAll(files), nil
}
