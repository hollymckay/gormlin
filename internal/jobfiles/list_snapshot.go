package jobfiles

// unfinishedSnapshots returns the index entries of kind (empty for all kinds)
// that are not final yet, oldest first, as the immutable snapshots the index
// holds. It exists so a caller that only wants unfinished jobs (ListUnfinished)
// filters the index under mu and collects just those pointers, instead of
// listing every entry and cloning every body before filtering. Terminal entries
// of a tracked kind stay in the index for their envelopes, so without this
// filter they would be read and discarded.
//
// Like ListSnapshots it copies only pointers while the index is held, and the
// snapshots are never modified afterwards, so the caller may keep them past mu
// and ask a single one for its own Job when it needs a body.
func (s *Store) unfinishedSnapshots(kind string) ([]*JobSnapshot, error) {
	finish, err := s.beginUse()
	if err != nil {
		return nil, err
	}
	defer finish()
	s.mu.Lock()
	if err := s.awaitListedLocked(kind); err != nil {
		s.mu.Unlock()
		return nil, err
	}
	// No len(s.active) capacity: only a fraction of the index is unfinished.
	var snapshots []*JobSnapshot
	for _, snap := range s.active {
		if (kind == "" && snap.job.Kind != DAGReplayKind) || snap.job.Kind == kind {
			if isTerminalState(snap.job.State) {
				continue
			}
			snapshots = append(snapshots, snap)
		}
	}
	s.mu.Unlock()
	sortSnapshots(snapshots)
	return snapshots, nil
}

// ListEach returns every active job of kind ("" for all kinds), oldest first, one row at a time and each with its own copy of Body. It is kept for child_state_load.go until that caller moves to ListSnapshots; it is built on it, so the rows are listed as pointers and a body is copied or decoded only when its row is yielded (a caller that stops early pays for no body beyond the rows it read). The caller owns each yielded Body.
func (s *Store) ListEach(kind string) (iter.Seq[Job], error) {
	snaps, err := s.ListSnapshots(kind)
	if err != nil {
		return nil, err
	}
	return func(yield func(Job) bool) {
		for _, snap := range snaps {
			if !yield(snap.Job()) {
				return
			}
		}
	}, nil
}
