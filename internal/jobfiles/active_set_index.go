package jobfiles

// BuildIndexInBackground starts an explicit full listing and reports its result.
func (s *Store) BuildIndexInBackground(trigger string) <-chan error {
	done := make(chan error, 1)
	if !s.beginIndexWork() {
		done <- ErrStoreClosed
		return done
	}
	go func() {
		defer s.indexWork.Done()
		s.mu.Lock()
		if !s.allIndexed && trigger != "" {
			s.indexTrigger = trigger
		}
		err := s.awaitActiveLocked()
		s.mu.Unlock()
		done <- err
	}()
	return done
}
