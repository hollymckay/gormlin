package jobfiles

// CountActive counts the active jobs of kind in state from the in-process
// index. No job is copied: a count for the window's header is a map walk, so
// it holds the placement lock no longer than that. A count of an unfinished
// state (running or held) is answered from the active set, which
// holds exactly those jobs, so it does not build the full index.
func (s *Store) CountActive(kind, state string) (int, error) {
	if !isTerminalState(state) && state != StateInterrupted {
		jobs, err := s.listFromSet(kind, false)
		if err != nil {
			return 0, err
		}
		n := 0
		for _, job := range jobs {
			if job.State == state {
				n++
			}
		}
		return n, nil
	}
	finish, err := s.beginUse()
	if err != nil {
		return 0, err
	}
	defer finish()
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.awaitListedLocked(kind); err != nil {
		return 0, err
	}
	n := 0
	for _, snap := range s.active {
		if snap.job.Kind == kind && snap.job.State == state {
			n++
		}
	}
	return n, nil
}
