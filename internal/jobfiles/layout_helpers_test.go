package jobfiles

import "sort"

// readActiveFolder reads every kind's active folder from disk (tests: the truth to compare the index with).
func (s *Store) readActiveFolder() (builtIndex, error) {
	kinds, err := s.knownKinds(true)
	if err != nil {
		return builtIndex{}, err
	}
	all := builtIndex{index: map[string]*JobSnapshot{}}
	for _, kind := range kinds {
		built, err := s.readKindFolder(KindFolder(kind))
		if err != nil {
			return builtIndex{}, err
		}
		for id, job := range built.index {
			all.index[id] = job
		}
		all.failures = append(all.failures, built.failures...)
		all.files += built.files
		all.bytes += built.bytes
	}
	return all, nil
}

// readActiveFoldersLocked is the serial read of every kind's active folder, oldest first (tests).
func (s *Store) readActiveFoldersLocked() ([]Job, []jobReadFailure, error) {
	kinds, err := s.knownKinds(true)
	if err != nil {
		return nil, nil, err
	}
	var jobs []Job
	var failures []jobReadFailure
	for _, kind := range kinds {
		got, failed, err := s.readFolderLocked(KindFolder(kind))
		if err != nil {
			return nil, nil, err
		}
		jobs, failures = append(jobs, got...), append(failures, failed...)
	}
	sortJobs(jobs)
	return jobs, failures, nil
}

// activeIDs lists the ids of every kind's active envelopes by file name (tests).
func (s *Store) activeIDs() ([]string, error) {
	kinds, err := s.knownKinds(true)
	if err != nil {
		return nil, err
	}
	var ids []string
	for _, kind := range kinds {
		names, err := s.files.List(KindFolder(kind), ".json")
		if err != nil {
			return nil, err
		}
		for _, name := range names {
			ids = append(ids, name[:len(name)-len(".json")])
		}
	}
	sort.Strings(ids)
	return ids, nil
}
