package jobfiles

import (
	"fmt"
	"os"
)

func (s *Store) exists(rel string) (bool, error) {
	abs, err := s.files.Path(rel)
	if err != nil {
		return false, err
	}
	_, err = os.Stat(abs)
	if IsMissing(err) {
		return false, nil
	}
	return err == nil, err
}

// readRetainedLocked reads id's envelope from whichever folder holds it, looking in hint's folders first ("" when
// the caller does not know the kind). It returns the folder it was read from.
func (s *Store) readRetainedLocked(id, hint string) (Job, string, error) {
	if _, err := path(id); err != nil {
		return Job{}, "", err
	}
	folder, err := s.jobFolderLocked(id, hint)
	if err != nil {
		return Job{}, "", err
	}
	var job Job
	err = s.files.ReadJSON(folder+"/"+id+".json", &job)
	if err == nil && (job.ID != id || job.Kind == "" || job.State == "") {
		err = fmt.Errorf("job %s has an invalid envelope", id)
	}
	return job, folder, err
}

// ReadRetained resolves one envelope across both homes without hiding corruption, without the jobs-home mutex: the
// placement is a few stats and the file is read through a handle that shares delete (read_offlock.go says why a
// concurrent write, move or delete is safe against it).
func (s *Store) ReadRetained(id string) (Job, bool, error) {
	finish, err := s.beginUse()
	if err != nil {
		return Job{}, false, err
	}
	defer finish()
	if _, err := path(id); err != nil {
		return Job{}, false, err
	}
	// No jobs-home mutex: jobFolderLocked only stats and reads the kind and month maps (read_offlock.go).
	job, folder, err := s.readPlacedEnvelope(id, func() (string, error) {
		return s.jobFolderLocked(id, s.kindHint(id))
	})
	return job, homeArchived(folder), err
}

// sidecarPathLocked is where id's sidecar of ext is: beside the envelope, or in the kind's other folder when a
// move left it there.
func (s *Store) sidecarPathLocked(id, ext string) (string, error) {
	return s.sidecarPathHinted(id, ext, s.kindHintLocked(id))
}

// sidecarPath is sidecarPathLocked for a reader that holds no jobs-home mutex (read_offlock.go): the hint comes
// from the lock-free kind map, and the lookup itself only stats and reads the kind and month maps.
func (s *Store) sidecarPath(id, ext string) (string, error) {
	return s.sidecarPathHinted(id, ext, s.kindHint(id))
}

func (s *Store) sidecarPathHinted(id, ext, hint string) (string, error) {
	home, err := s.jobFolderLocked(id, hint)
	if err != nil {
		return "", err
	}
	placed, err := s.uniqueInKind(id, ext, homeKind(home))
	if err != nil {
		return "", err
	}
	if placed != "" {
		home = placed
	}
	return home + "/" + id + ext, nil
}

// WithLogPath keeps placement stable through a bounded read. The callback must
// not call a kind owner or this Store: owner -> placement is the lock order.
func (s *Store) WithLogPath(id string, read func(string) error) error {
	finish, err := s.beginUse()
	if err != nil {
		return err
	}
	defer finish()
	if _, err := path(id); err != nil {
		return err
	}
	// The read runs under the mutex: the callback opens the log itself and need not share delete, so an archive
	// move renaming the log meanwhile could fail. Its hold is logged (lockFor).
	defer s.lockFor("output log read")()
	rel, err := s.sidecarPathLocked(id, LogExt)
	if err != nil {
		return err
	}
	return read(rel)
}

// indexAfterMoveLocked settles the index after an archive or unarchive of id.
func (s *Store) indexAfterMoveLocked(id, kind, to string, completed bool) {
	if !completed {
		if kind == TrackedDAGKind {
			s.dagSummaryUncertainLocked(id, "job move partially completed")
		}
		s.dropIndexLocked(id, "job move partially completed")
		return
	}
	if homeArchived(to) {
		if kind == "command" && s.aset.jobs[id].RecoveryPending {
			s.removeHistoryLocked(id, kind)
			return
		}
		s.indexRemoveLocked(id, kind)
		return
	}
	var job Job
	if err := s.files.ReadJSON(to+"/"+id+".json", &job); err != nil {
		if kind == TrackedDAGKind {
			s.dagSummaryUncertainLocked(id, "unarchived run could not be read")
		}
		s.dropIndexLocked(id, "unarchived job could not be read: "+err.Error())
		return
	}
	s.indexPutEnvelopeLocked(job, false)
	if m := s.aset.members[id]; m.LegacyAt != nil && job.UpdatedAt.Equal(*m.LegacyAt) {
		job.RecoveryPending = true
	}
	s.asetPutLocked(job)
	if kind == TrackedDAGKind {
		s.dagSummaryChangedLocked(id, job)
	}
}
