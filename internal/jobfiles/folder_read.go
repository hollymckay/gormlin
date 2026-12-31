package jobfiles

// readFolderLocked reads every job file in folder (one kind's folder) while the caller holds mu.
// A file that cannot be read is collected for logging after the lock is released.
func (s *Store) readFolderLocked(folder string) ([]Job, []jobReadFailure, error) {
	names, err := s.files.List(folder, ".json")
	if err != nil {
		return nil, nil, err
	}
	jobs := make([]Job, 0, len(names))
	var failures []jobReadFailure
	for _, name := range names {
		var job Job
		if err := s.files.ReadJSON(folder+"/"+name, &job); err != nil {
			failures = append(failures, jobReadFailure{file: folder + "/" + name, err: err})
			continue
		}
		jobs = append(jobs, job)
	}
	return jobs, failures, nil
}

type jobReadFailure struct {
	file string
	err  error
}

func (s *Store) logReadFailures(failures []jobReadFailure) {
	for _, failure := range failures {
		if homeArchived(failure.file) && IsMissing(failure.err) {
			s.log.Info("archived job file left out of listing", "module", "jobs", "file", failure.file, "cause", failure.err)
			continue
		}
		s.log.Error("job file unreadable", "module", "jobs", "file", failure.file, "error", failure.err.Error(), "effect", "job skipped; it will not appear in Jobs")
	}
}
