//go:build !palacescale

package palace

// corpusinc_review_parallel_test.go — corpusinc_review (gormlin_bugs:580 and
// :570): one shared long-lived service answers six conversations at once
// while a writer lands random real writes (with the automatic embedder
// running too). Each conversation keeps every ViewSet it acquired and, a third
// of the time, answers again over one of its OLDER ViewSets, and a seventh
// goroutine answers only over the very first ViewSet, so corpora derive
// forwards and backwards from whatever the slot holds while other recalls
// derive from it. Afterwards every answer must equal a brand new service's
// over the same ViewSet. Run under -race: no retained or derived corpus (nor
// the flat FieldStats and AnchorIndex every derived one shares) may be
// written once published.

import ()

func (s *RecallService) crSlots() map[recallCorpusSlot]recallCorpusHeld {
	s.corpora.mu.Lock()
	defer s.corpora.mu.Unlock()
	out := map[recallCorpusSlot]recallCorpusHeld{}
	for k, v := range s.corpora.slots {
		out[k] = v
	}
	return out
}
