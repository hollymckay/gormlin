package jobfiles

// ListArchived reads jobs/archive/<kind>/ and its month folders on demand ("" for every kind but the DAG replay kind).
func (s *Store) ListArchived(kind string) ([]Job, error) {
	finish, err := s.beginUse()
	if err != nil {
		return nil, err
	}
	defer finish()
	kinds := []string{kind}
	if kind == "" {
		if kinds, err = s.knownKinds(true); err != nil {
			return nil, err
		}
	} else if checkKind(kind) != nil {
		return nil, nil
	}
	var folders []string
	for _, k := range kinds {
		if kind == "" && k == DAGReplayKind {
			continue
		}
		homes, err := s.listedArchiveHomes(k)
		if err != nil {
			return nil, err
		}
		folders = append(folders, homes...)
	}
	var jobs []Job
	var failures []jobReadFailure
	s.mu.Lock()
	for _, folder := range folders {
		got, failed, readErr := s.readFolderLocked(folder)
		jobs, failures = append(jobs, got...), append(failures, failed...)
		if readErr != nil {
			err = readErr
			break
		}
	}
	s.mu.Unlock()
	sortJobs(jobs)
	s.logReadFailures(failures)
	return jobs, err
}
