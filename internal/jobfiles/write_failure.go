package jobfiles

import (
	"errors"
	"os"
)

// A failed envelope write is this process's own failure: it knows the content
// it meant to write and is the only writer of the file. The file now holds the
// old bytes or the new bytes; either way the next write of the id replaces it.
// So the failure is logged once with its cause, the in-flight entry is ended
// before the call returns, and nothing is refused afterwards.
//
// What the in-memory index holds: it is left as it was (the last content known
// to be on disk), and that one file is re-read in the background to learn what
// the failed write really left. The index is not filled with the content the
// write meant to produce, because the caller was told the write failed and the
// list must not show a state the caller was told did not happen. The index is
// never dropped: other readers keep the last index and no cold rebuild runs on
// the request path. Until the re-read settles, an identical rewrite of this id
// is not skipped as "unchanged" (write.go), so the file is always repaired by
// the next write.

type writeFailure struct {
	id, kind, home, stage string
	cause                 error
	gen                   uint64 // 0: the file is known untouched, nothing to re-read
}

// writeFailureTestHooks exposes the asynchronous settlement boundary to tests.
// Production stores leave this nil; callbacks never participate in admission.
type writeFailureTestHooks struct {
	beforeReread func()
	settled      func()
}

// failEnvelopeWriteLocked ends the in-flight entry of a write that failed (or
// panicked) and hands the logging and the one-file re-read to a goroutine, as
// a log handler may list jobs and the caller still holds the store mutex.
func (s *Store) failEnvelopeWriteLocked(entry *envelopeWrite, cause error) {
	id := entry.job.ID
	if s.writesInFlight[id] != entry {
		return // already settled
	}
	s.completeEnvelopeWriteLocked(id)
	s.uncertainRecoveryLocked(id)
	f := writeFailure{id: id, kind: entry.job.Kind, home: entry.home, stage: entry.stage, cause: cause}
	if f.stage == "" {
		f.stage = stageReplace
	}
	if f.stage != stageBeforeRename {
		s.rereadGen++
		if s.rereads == nil {
			s.rereads = make(map[string]uint64)
		}
		s.rereads[id] = s.rereadGen
		f.gen = s.rereadGen
	}
	if f.kind == TrackedDAGKind {
		if f.gen != 0 {
			s.dagSummaryUncertainLocked(id, "run write outcome uncertain")
		} else {
			s.kickDAGSummary(s.dagSummary.project)
		}
	}
	go s.settleWriteFailure(f)
}

func (s *Store) settleWriteFailure(f writeFailure) {
	hooks := s.writeFailureTestHooks
	if hooks != nil && hooks.settled != nil {
		defer hooks.settled()
	}
	effect := "nothing is blocked; the next write of this job replaces the file"
	if f.gen != 0 {
		effect += "; this one file is being re-read to refresh the list"
	}
	s.log.Warn("job file write failed", "module", "jobs", "job_id", f.id, "kind", f.kind, "stage", f.stage, "cause", f.cause.Error(), "effect", effect)
	if f.gen == 0 {
		return
	}
	s.lifeMu.Lock()
	closed := s.closed
	s.lifeMu.Unlock()
	if closed {
		return // the next start reads the file
	}
	// Read without the store mutex, sharing delete (readEnvelopeFile), so a move of the file is not refused meanwhile.
	if hooks != nil && hooks.beforeReread != nil {
		hooks.beforeReread()
	}
	job, _, readErr := s.readEnvelopeFile(f.home + "/" + f.id + ".json")
	s.mu.Lock()
	settled := s.rereads[f.id] == f.gen
	if settled {
		delete(s.rereads, f.id)
		switch {
		case homeArchived(f.home):
			// An archived envelope is not in the index.
		case readErr == nil:
			// The compact catalog was invalidated on failure and reads the
			// retained placement itself. This asynchronous read can predate
			// a move or delete of the same file.
			s.indexPutEnvelopeLocked(job, false)
		case errors.Is(readErr, os.ErrNotExist):
			s.indexRemoveLocked(f.id, f.kind)
		default:
			// The set may now be behind the file: stop trusting it (the index itself stays).
			s.uncertainRecoveryLocked(f.id)
		}
	}
	s.mu.Unlock()
	if settled && readErr != nil && !errors.Is(readErr, os.ErrNotExist) {
		s.log.Warn("job file re-read failed", "module", "jobs", "job_id", f.id, "kind", f.kind, "cause", readErr.Error(), "effect", "the list keeps the last content it had; the next write of this job replaces the file")
	}
}
