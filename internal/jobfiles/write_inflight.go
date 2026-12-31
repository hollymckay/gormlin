package jobfiles

import (
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"time"

	"github.com/jeffpierce/gormlin/internal/filestore"
)

// sameFileWait bounds how long a writer waits for an earlier write of the same
// job that is still doing its file I/O outside the store mutex.
const sameFileWait = 2 * time.Second

// Stages of a failed physical write, logged as "stage".
const (
	stageBeforeRename = "before_rename" // the replacement never started: the file is untouched
	stageReplace      = "replace"       // rename or sync failed: the file holds the old or the new bytes
)

var errWritePanicked = errors.New("the write panicked")

// Encoding and the file-size bound are provable prewrite failures. Perform
// them before installing the in-flight entry or exposing a notify slot.
func validateEnvelopeWrite(job Job) error {
	_, err := envelopeSize(job)
	return err
}

// envelopeSize is the size of the file a write of job produces, and the same
// encoding check as validateEnvelopeWrite.
func envelopeSize(job Job) (int, error) {
	data, err := json.MarshalIndent(job, "", "  ")
	if err != nil {
		return 0, fmt.Errorf("encode job %s: %w", job.ID, err)
	}
	// The size the file will have on disk, body and newline, checked against the bound exactly as PrepareJSON
	// checks it, so nothing this passes is refused at the write or by a reader.
	return filestore.CheckJSONFile(fmt.Sprintf("job %s envelope", job.ID), data)
}

// envelopeWrite is one envelope write while it is running. It exists from
// just before the physical write until the write returns, success or failure
// (completeEnvelopeWriteLocked, failEnvelopeWriteLocked); it never outlives the
// call that made it, so a failed write cannot block a later one.
type envelopeWrite struct {
	job         Job
	home        string
	watch       *finalizationWatch
	revision    uint64
	control     *controlCredit
	originalPin *FinalizationPin
	inFlight    bool   // root mutex released: the physical writer has not returned yet
	stage       string // set by physicalWrite
	// prepared, when set, is this very envelope already written and synced to a temp file beside entry.home's
	// file before the root mutex was taken (prepareEnvelope); physicalWrite then only renames it into place.
	prepared *filestore.PreparedJSON
}

// writeEnvelopeLocked records the write in flight, runs it, and on failure
// settles it (log, in-memory state) before returning the writer's own error.
// On success the caller projects the index and calls completeEnvelopeWriteLocked.
// Caller already holds the root mutex and has invalidated other observations.
func (s *Store) writeEnvelopeLocked(home string, job Job) (err error) {
	return s.writeEnvelopeWithControlLocked(home, job, nil, nil)
}

func (s *Store) writeEnvelopeWithControlLocked(home string, job Job, reservation *ControlWriteReservation, originalPin *FinalizationPin) (err error) {
	return s.writeEnvelopePreparedLocked(home, job, reservation, originalPin, nil)
}

// writeEnvelopePreparedLocked is writeEnvelopeWithControlLocked with the envelope's file already prepared, or nil
// to write it whole here. prepared must hold exactly job and replace home's file of job.ID.
func (s *Store) writeEnvelopePreparedLocked(home string, job Job, reservation *ControlWriteReservation, originalPin *FinalizationPin, prepared *filestore.PreparedJSON) (err error) {
	entry, err := s.installEnvelopeAttemptLocked(home, job, reservation, originalPin)
	if err != nil {
		return err
	}
	entry.prepared = prepared
	finished := false
	defer func() {
		if finished && err == nil {
			return
		}
		cause := err
		if !finished {
			cause = errWritePanicked
		}
		s.failEnvelopeWriteLocked(entry, cause)
	}()
	err = s.physicalWrite(entry)
	finished = true
	return err
}

// installEnvelopeAttemptLocked publishes the write in flight before physical I/O.
func (s *Store) installEnvelopeAttemptLocked(home string, job Job, reservation *ControlWriteReservation, originalPin *FinalizationPin) (*envelopeWrite, error) {
	root := s.rootAuthority
	if err := checkKind(job.Kind); err != nil {
		return nil, fmt.Errorf("job %s: %w", job.ID, err)
	}
	if homeKind(home) != job.Kind {
		return nil, fmt.Errorf("job %s of kind %q cannot be written into %s", job.ID, job.Kind, home)
	}
	if err := s.checkEnvelopeAdmissionLocked(job.ID); err != nil {
		return nil, err
	}
	s.noteKind(job.Kind) // its folder may be created by this write
	if reservation != nil && (reservation.credit == nil || reservation.credit.root != root || reservation.attached || !reflect.DeepEqual(reservation.next, job)) {
		return nil, ErrFinalizationChanged
	}
	if !homeArchived(home) || job.Kind == "command" {
		if err := s.admitRecoveryLocked(job); err != nil {
			return nil, err
		}
	}
	if !retainRoot(root) {
		return nil, ErrStoreClosed
	}
	if root.finalization == nil {
		root.finalization = make(map[string]*finalizationWatch)
	}
	watch := root.finalization[job.ID]
	if watch == nil {
		watch = &finalizationWatch{}
		root.finalization[job.ID] = watch
	}
	if watch.exhausted {
		releaseRoot(root)
		return nil, ErrFinalizationChanged
	}
	watch.refs++
	entry := &envelopeWrite{job: cloneJob(job), home: home, watch: watch, revision: watch.revision, originalPin: originalPin}
	if reservation != nil {
		entry.control = reservation.credit
		reservation.attached = true
	}
	if root.writesInFlight == nil {
		root.writesInFlight = make(map[string]*envelopeWrite)
	}
	delete(s.rereads, job.ID) // a late read cannot settle a newer reservation
	root.writesInFlight[job.ID] = entry
	return entry, nil
}

// physicalWrite does the file I/O and records, for a failure, how far it got.
func (s *Store) physicalWrite(entry *envelopeWrite) error {
	name := entry.home + "/" + entry.job.ID + ".json"
	entry.stage = stageReplace
	if s.writeJSON != nil {
		// Test or other injected writers have no trusted stage provenance.
		return s.writeJSON(name, entry.job)
	}
	if entry.prepared != nil {
		blockedBeforeRename, err := entry.prepared.ReplaceWithProbe()
		if err != nil && blockedBeforeRename {
			entry.stage = stageBeforeRename
		}
		return err
	}
	blockedBeforeRename, err := s.files.WriteJSONWithReplacementProbe(name, entry.job)
	if err != nil && blockedBeforeRename {
		entry.stage = stageBeforeRename
	}
	return err
}

// completeEnvelopeWriteLocked ends the in-flight entry of id: after the write
// and its index projection succeeded, or (failEnvelopeWriteLocked) after it failed.
func (s *Store) completeEnvelopeWriteLocked(id string) {
	entry := s.writesInFlight[id]
	if entry == nil {
		panic("jobfiles: missing retained write attempt")
	}
	delete(s.writesInFlight, id)
	delete(s.rereads, id) // a committed write is the newest word on this file
	dropUncertainWatchLocked(s.rootAuthority, id, entry.watch)
	if entry.control != nil {
		entry.control.release()
	}
	releaseRoot(s.rootAuthority)
}

// checkEnvelopeAdmissionLocked refuses only what could corrupt: a second write
// of the same file while an earlier one is still inside its file I/O, and an
// exhausted revision counter. A failed earlier write is not a reason to refuse.
func (s *Store) checkEnvelopeAdmissionLocked(id string) error {
	if s.writesInFlight[id] != nil {
		return fmt.Errorf("job %s: an earlier write of this job is still running: %w", id, ErrFinalizationBusy)
	}
	if watch := s.finalization[id]; watch != nil && watch.exhausted {
		return ErrFinalizationChanged
	}
	return nil
}

// awaitSameFileLocked lets an earlier write of the same job finish its file I/O
// (pinned writers release the store mutex for it). It waits on this job only;
// every other job's reads and writes proceed meanwhile. Returns with mu held.
func (s *Store) awaitSameFileLocked(id string) error {
	if s.writesInFlight[id] == nil {
		return nil
	}
	deadline := time.Now().Add(sameFileWait)
	for s.writesInFlight[id] != nil {
		if time.Now().After(deadline) {
			return fmt.Errorf("job %s: an earlier write of this job is still running after %s: %w", id, sameFileWait, ErrFinalizationBusy)
		}
		s.mu.Unlock()
		time.Sleep(time.Millisecond)
		s.mu.Lock()
	}
	return nil
}

func dropUncertainWatchLocked(root *rootAuthority, id string, watch *finalizationWatch) {
	if root.finalization[id] == watch {
		watch.refs--
		if watch.refs == 0 {
			delete(root.finalization, id)
		}
	}
}
