package jobfiles

import (
	"errors"
	"fmt"
)

// ErrRetainedEnvelopeMissing means the exact lookup checked every home.
var ErrRetainedEnvelopeMissing = errors.New("retained job envelope is missing")

// ReadRetainedKindExact reads the exact envelope across a known kind's active,
// flat archive, and monthly archive folders. Probe all known months; the calendar
// is published before any file can enter a new month. Stat errors propagate.
//
// It takes no jobs-home mutex (read_offlock.go): the folder listing and the stats need none, and the envelope is
// read through a handle that shares delete. A move is one rename, so a lookup that straddles one can find the
// envelope nowhere or find it and then fail the open; it looks again, readLooks times, and it answers "missing" or
// "two copies" only from a still placement generation (placement_generation.go). Under the mutex, at boot, the DAG
// worker roster made ~140 of these in a row, each holding it 5-10 ms (up to 54 ms) while every other job read and
// write waited.
func (s *Store) ReadRetainedKindExact(kind, id string) (Job, bool, error) {
	finish, err := s.beginUse()
	if err != nil {
		return Job{}, false, err
	}
	defer finish()
	if _, err := path(id); err != nil {
		return Job{}, false, err
	}
	var job Job
	var archived bool
	var last error
	for look := 1; look <= readLooks; look++ {
		before := s.placementWord(id)
		job, archived, last = s.readRetainedKindExactOnce(kind, id)
		still := placementStill(before) && before == s.placementWord(id)
		if last == nil {
			s.noteKindHint(job)
			return job, archived, nil
		}
		if !placementUnsettled(last) || still {
			return job, archived, last // an unreadable folder, or a still placement's own answer
		}
	}
	return Job{}, false, s.placementKeptMoving(id, kind, last)
}

func (s *Store) readRetainedKindExactOnce(kind, id string) (Job, bool, error) {
	if err := checkKind(kind); err != nil {
		return Job{}, false, err
	}
	var home string
	for _, folder := range s.kindHomes(kind) {
		exists, err := s.exists(folder + "/" + id + ".json")
		if err != nil {
			return Job{}, false, err
		}
		if !exists {
			continue
		}
		if home != "" {
			return Job{}, false, fmt.Errorf("job %s has conflicting envelope copies; both preserved: %w", id, errConflictingCopies)
		}
		home = folder
	}
	if home == "" {
		return Job{}, false, ErrRetainedEnvelopeMissing
	}
	job, err := s.readActiveExactIn(home, id)
	if err == nil && job.Kind != kind {
		err = fmt.Errorf("job %s has kind %s in the %s folder", id, job.Kind, kind)
	}
	return job, homeArchived(home), err
}
