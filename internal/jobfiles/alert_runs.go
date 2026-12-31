package jobfiles

// LiveRunAlerts returns holds, terminal outcomes published this session and
// the exact older runs named by interrupted sends or notification clicks.
// A history request instead uses ListEnvelopes(TrackedDAGKind).
func (s *Store) LiveRunAlerts(exact []string) ([]Job, error) {
	finish, err := s.beginUse()
	if err != nil {
		return nil, err
	}
	defer finish()
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.ensureActiveSetLocked(); err != nil {
		return nil, err
	}
	var out []Job
	for _, job := range s.aset.jobs {
		if job.Kind == TrackedDAGKind && job.State == StateHeld {
			out = append(out, job)
		}
	}
	for _, job := range s.aset.finishedRuns {
		out = append(out, job)
	}
	for _, id := range exact {
		if _, ok := s.aset.finishedRuns[id]; ok {
			continue
		}
		job, err := s.activeHeader(TrackedDAGKind, id)
		if IsMissing(err) {
			continue
		}
		if err != nil {
			return nil, err
		}
		if job.State == StateDone || job.State == StateFailed {
			out = append(out, job)
		}
	}
	return out, nil
}
