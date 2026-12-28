package jobfiles

import "time"

// awaitActiveLocked returns with mu held and every kind's jobs in s.active (s.allIndexed): what a listing of all
// kinds, the active-set rebuild and the boot's background build need. It builds the kinds not built yet one after
// another, releasing mu while each folder is read. A kind built by another caller meanwhile is joined, not read
// again. The trigger the caller set (s.indexTrigger) names every kind build it starts.
func (s *Store) awaitActiveLocked() error {
	trigger := s.indexTrigger
	s.indexTrigger = ""
	started := time.Now()
	for !s.allIndexed {
		kinds, err := s.knownKinds(true) // a listing of every kind re-reads which kinds have a folder
		if err != nil {
			return err
		}
		for _, kind := range kinds {
			if err := s.awaitKindLocked(kind, trigger); err != nil {
				return err
			}
		}
		if s.allIndexed {
			break
		}
		kinds, err = s.knownKinds(false) // a kind created while the others were read is read too
		if err != nil {
			return err
		}
		complete := true
		for _, kind := range kinds {
			complete = complete && s.indexedKinds[kind]
		}
		if complete {
			logs := s.markAllIndexedLocked(kinds, trigger, started)
			s.mu.Unlock() // a log handler may list jobs; callers already expect mu to be released meanwhile
			for _, fn := range logs {
				fn()
			}
			s.mu.Lock()
		}
	}
	return nil
}

// markAllIndexedLocked records that every kind is in the index and runs what waited for that: the active set's
// adoption of the full index and the AfterIndexBuilt callers. It returns the logs, to run once mu is released.
func (s *Store) markAllIndexedLocked(kinds []string, trigger string, started time.Time) []func() {
	s.allIndexed = true
	s.indexDropCause = ""
	if s.active == nil {
		s.active = make(map[string]*JobSnapshot)
	}
	var logs []func()
	if after := s.asetAdoptLocked(s.active, s.indexedBytes, started); after != nil {
		logs = append(logs, after)
	}
	afterBuilt := s.afterIndex
	s.afterIndex = nil
	for _, fn := range afterBuilt {
		go fn() // callers that served a listing without the index and asked to be told (AfterIndexBuilt)
	}
	jobs, bytes := len(s.active), s.indexedBytes
	return append(logs, func() {
		s.log.Info("jobs index built for every kind", "module", "jobs", "kinds", len(kinds), "jobs", jobs, "bytes", bytes, "trigger", trigger,
			"elapsed_ms", time.Since(started).Milliseconds())
	})
}

// indexPutLocked records a committed envelope write. Before the kind's index exists the write is kept in its
// running build's overlay (if any); with no build there is nothing to keep, the next build reads the file.
func (s *Store) indexPutLocked(job Job) {
	s.indexPutEnvelopeLocked(job, true)
}

func (s *Store) indexPutEnvelopeLocked(job Job, committed bool) {
	s.asetPutLocked(job)
	job = cloneJob(job)
	if committed && job.Kind == TrackedDAGKind {
		s.dagSummaryChangedLocked(job.ID, job)
	}
	if s.allIndexed && !s.indexedKinds[job.Kind] && s.builds[job.Kind] == nil {
		// Every kind was indexed before this kind had a folder: its index is what is written from now on.
		if s.indexedKinds == nil {
			s.indexedKinds = make(map[string]bool)
		}
		s.indexedKinds[job.Kind] = true
	}
	switch {
	case s.indexedKinds[job.Kind]:
		if s.active == nil {
			s.active = make(map[string]*JobSnapshot)
		}
		// A write is published raw on purpose: compressing here would either
		// run the codec under mu or delay the caller's receipt. Large child
		// bodies this index picks up at boot are frozen then (freezeJob).
		s.active[job.ID] = &JobSnapshot{job: job}
	case s.builds[job.Kind] != nil:
		s.builds[job.Kind].overlay[job.ID] = &JobSnapshot{job: job}
	}
}

// indexRemoveLocked records that the envelope left the active folder.
func (s *Store) indexRemoveLocked(id, kind string) {
	if kind == TrackedDAGKind {
		s.dagSummaryChangedLocked(id, Job{})
	}
	s.asetRemoveLocked(id)
	switch {
	case s.indexedKinds[kind]:
		delete(s.active, id)
	case s.builds[kind] != nil:
		s.builds[kind].overlay[id] = nil
	}
}

// dropIndexLocked forgets the index of every kind because a write's outcome is unknown; builds running now are
// stale and are discarded at their swap. cause is logged by the next build.
func (s *Store) dropIndexLocked(cause string) {
	s.asetDropLocked(cause)
	s.active, s.indexedKinds, s.allIndexed, s.indexedBytes = nil, nil, false, 0
	s.indexDropCause = cause // logged by the next build; never log under mu (a log handler may list jobs)
	for _, b := range s.builds {
		if b.invalid == "" {
			b.invalid = cause
		}
	}
}

// kindIndexedLocked reports whether listing kind ("" for every kind) is answered from the index without a build.
func (s *Store) kindIndexedLocked(kind string) bool {
	if kind == "" {
		return s.allIndexed
	}
	return s.indexedKinds[kind]
}

// awaitListedLocked builds what a listing of kind ("" for every kind) needs.
func (s *Store) awaitListedLocked(kind string) error {
	if kind == "" {
		return s.awaitActiveLocked()
	}
	if checkKind(kind) != nil {
		return nil // no job can have a kind that names no folder: the listing is empty
	}
	return s.awaitKindLocked(kind, "")
}
