package dag

// insert adds a new run, assigning the next sequence. The registry lock is
// held only to hand out the sequence and to publish the run; the file write
// happens under the new run's own lock.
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
	s.mu.Lock()
	if err := s.loadLocked(&notices); err != nil {
		s.mu.Unlock()
		return err
	}
	for _, o := range s.reg.runs {
		if o.Sequence >= r.Sequence {
			r.Sequence = o.Sequence + 1
		}
	}
	if r.Sequence <= s.reg.lastSeq {
		r.Sequence = s.reg.lastSeq + 1
	}
	if r.Sequence == 0 {
		r.Sequence = 1
	}
	s.reg.lastSeq = r.Sequence
	revision := s.reg.catalog + 1
	s.mu.Unlock()
	if r.CreateReplay != nil {
		// The original receipt is part of this run's atomic envelope. The
		// revision describes this insertion, not a later unrelated update.
		r.CreateReplay.Result.Revision = revision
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
	s.reg.runs[r.RunID] = liveRunHeader(r)
	s.reg.catalog++
	s.mu.Unlock()
	return nil
}
