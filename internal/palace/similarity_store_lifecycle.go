package palace

import "errors"

// Close retires registered similarity data without holding the Store mutex,
// stops the citation retry loop (its pending rows are in the catalog file
// and resume on the next Open), waits for Open's citation sweep to end (it
// reads, and can repair, database files, so it must not outlive Close; a
// database file read already under way finishes first), closes the
// embedder's connection pool, and
// folds every journal holding state frames into its snapshot
// (store_close_checkpoint.go), so an earlier build can open the Palace.
func (s *Store) Close() error {
	if s == nil {
		return nil
	}
	s.similarityMu.Lock()
	if s.similarityClosed {
		s.similarityMu.Unlock()
		return nil
	}
	s.similarityClosed = true
	if s.citeStop != nil {
		close(s.citeStop)
	}
	projections := s.similarityProjections
	s.similarityProjections, s.similarityPrimary = nil, nil
	s.similarityMu.Unlock()
	if s.citeOpenSwept != nil { // nil only on a Store not built by Open
		<-s.citeOpenSwept
	}
	s.embeddingPool.close(s.log)
	err := s.closeCheckpoints()
	for p := range projections {
		err = errors.Join(err, p.Close())
	}
	return err
}

func (s *Store) registerSimilarityProjection(p *SimilarityProjection) bool {
	s.similarityMu.Lock()
	defer s.similarityMu.Unlock()
	if s.similarityClosed {
		return false
	}
	if s.similarityProjections == nil {
		s.similarityProjections = make(map[*SimilarityProjection]struct{})
	}
	s.similarityProjections[p] = struct{}{}
	s.similarityPrimary = p
	return true
}

func (s *Store) unregisterSimilarityProjection(p *SimilarityProjection) {
	s.similarityMu.Lock()
	delete(s.similarityProjections, p)
	if s.similarityPrimary == p {
		s.similarityPrimary = nil
		for other := range s.similarityProjections {
			s.similarityPrimary = other
			break
		}
	}
	s.similarityMu.Unlock()
}
