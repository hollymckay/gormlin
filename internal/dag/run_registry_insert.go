package dag

// insert reserves a durable cursor before taking the run write lock.
func (s *Store) insert(r *runDoc) (result error) {
	var notices []func()
	var attemptedHere bool
	defer func() {
		original := recover()
		if original == nil && result != nil {
			result = &runWriteDispositionError{RunID: r.RunID, AttemptedHere: attemptedHere, Cause: result}
		}
		defer func() {
			if original != nil {
				panic(original)
			}
		}()
		flushRunNotices(&notices)
	}()
	if err := s.loadRegistry(&notices); err != nil {
		return err
	}
	sequence, err := s.nextSequence()
	if err != nil {
		return err
	}
	r.Sequence = sequence
	revision := s.catalogRevision() + 1
	if r.CreateReplay != nil {
		// The original receipt is part of this run's atomic envelope. The
		// revision describes this insertion, not a later unrelated update.
		r.CreateReplay.Result.Revision = revision
	}
	if r.Workspace != nil {
		if err := s.registerCheckoutUse(r.RunID, r.Workspace.Selection.Path); err != nil {
			return err
		}
	}
	rl := s.runLock(r.RunID)
	rl.Lock()
	defer rl.Unlock()
	attempted, _, err := s.persistRunFile(r, nil, &notices)
	attemptedHere = attempted
	if err != nil {
		return err
	}
	s.mu.Lock()
	s.putRunLocked(r.RunID, r)
	s.mu.Unlock()
	return nil
}
