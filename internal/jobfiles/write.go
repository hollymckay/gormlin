package jobfiles

import (
	"errors"
	"fmt"
	"reflect"
	"time"

	"github.com/jeffpierce/gormlin/internal/filestore"
)

// Write replaces the job's file with job, stamping UpdatedAt.
func (s *Store) Write(job Job) error {
	var notify func()
	defer func() {
		if notify != nil {
			notify()
		}
	}()
	_, err := s.write(job, false, &notify)
	return err
}

// WriteIfAbsent creates an envelope only if neither active nor archived home
// contains it. A false result requires the caller to read and validate the
// existing owner record; it never replaces retained evidence.
func (s *Store) WriteIfAbsent(job Job) (bool, error) {
	var notify func()
	defer func() {
		if notify != nil {
			notify()
		}
	}()
	return s.write(job, true, &notify)
}

// WriteDeferred leaves the attempted-write notification to an outer owner.
// The caller must pass a fresh, non-nil slot and invoke its callback after
// releasing its locks, including during panic unwinding. A nil callback means
// the writer was not called.
func (s *Store) WriteDeferred(job Job, notify *func()) error {
	if notify == nil {
		return errors.New("job write requires a notification slot")
	}
	*notify = nil
	_, err := s.write(job, false, notify)
	return err
}

// WriteIfAbsentDeferred has the same notification and uncertainty contract as
// WriteDeferred; false with no error means a retained job already existed.
func (s *Store) WriteIfAbsentDeferred(job Job, notify *func()) (bool, error) {
	if notify == nil {
		return false, errors.New("job write requires a notification slot")
	}
	*notify = nil
	return s.write(job, true, notify)
}

// WriteReport is what one envelope write did. An owner that passes one takes
// the write's facts into its own unit event, so the writer emits no "job file
// written" line of its own for that write. It is filled before the write
// returns; Committed is false when the write failed or changed nothing.
type WriteReport struct {
	Committed     bool
	Bytes         int
	LockWait      time.Duration // waiting for the root envelope lock
	SameFileWait  time.Duration // waiting for an earlier write of this same job
	EnvelopeWrite time.Duration // the file write and its sync
	IndexUpdate   time.Duration
}

// WriteDeferredReport is WriteDeferred for an owner that records the write in
// its own event. report must be non-nil.
func (s *Store) WriteDeferredReport(job Job, notify *func(), report *WriteReport) error {
	if notify == nil || report == nil {
		return errors.New("job write requires a notification slot and a report")
	}
	*notify, *report = nil, WriteReport{}
	_, err := s.writeEnvelope(job, false, notify, nil, report)
	return err
}

// WriteIfAbsentDeferredReport is WriteIfAbsentDeferred for an owner that
// records the write in its own event. report must be non-nil.
func (s *Store) WriteIfAbsentDeferredReport(job Job, notify *func(), report *WriteReport) (bool, error) {
	if notify == nil || report == nil {
		return false, errors.New("job write requires a notification slot and a report")
	}
	*notify, *report = nil, WriteReport{}
	return s.writeEnvelope(job, true, notify, nil, report)
}

func (s *Store) write(job Job, onlyAbsent bool, notify *func()) (bool, error) {
	return s.writeEnvelope(job, onlyAbsent, notify, nil, nil)
}

// prepareEnvelope writes and syncs job's envelope to a temp file in its kind's active folder (the home of every
// write but an archived job's) and returns it with that folder. It prepares nothing for an injected test writer
// or a bad kind (both refused under the mutex), or when matched says the index already holds this envelope
// unchanged: that write is skipped under the mutex, and preparing it would only be disk I/O thrown away.
// matched is computed before the jobs-home lock (see matchingSnapshot), so no body comparison is prepared here.
func (s *Store) prepareEnvelope(job Job, matched bool) (*filestore.PreparedJSON, string, error) {
	if matched || s.writeJSON != nil || checkKind(job.Kind) != nil { // a bad kind is refused, with its cause, under the mutex
		return nil, "", nil
	}
	home := KindFolder(job.Kind)
	prepared, err := s.files.PrepareJSON(home+"/"+job.ID+".json", job)
	if err != nil {
		return nil, "", err
	}
	return prepared, home, nil
}

func (s *Store) writeControl(job Job, notify *func(), reservation *ControlWriteReservation) (bool, error) {
	return s.writeEnvelope(job, false, notify, reservation, nil)
}

// report, when non-nil, receives the write's facts and replaces the "job file
// written" line: its owner writes them in its own event.
func (s *Store) writeEnvelope(job Job, onlyAbsent bool, notify *func(), reservation *ControlWriteReservation, report *WriteReport) (bool, error) {
	_, err := path(job.ID)
	if err != nil {
		return false, err
	}
	if job.Kind == "" || job.State == "" {
		return false, fmt.Errorf("job %s needs a kind and a state", job.ID)
	}
	job = cloneJob(job)
	finish, err := s.beginUse()
	if err != nil {
		return false, err
	}
	attempted := false
	unchanged := false
	defer func() {
		if !attempted {
			finish()
		}
	}()
	// Registered before the lock so it runs after the unlock: a log handler may list jobs.
	defer func() {
		if unchanged {
			s.log.Debug("job file write skipped: envelope unchanged", "module", "jobs", "job_id", job.ID, "kind", job.Kind, "state", job.State)
		}
	}()
	now := time.Now().UTC()
	if job.CreatedAt.IsZero() {
		job.CreatedAt = now
	}
	if reservation == nil {
		job.UpdatedAt = now
	}
	bytes, err := envelopeSize(job)
	if err != nil {
		return false, err
	}
	// The slow part of the write (temp file, write, sync) happens here, before the jobs-home mutex: nobody can see
	// the temp file, so only the rename that puts it in place needs the mutex. It is a failure before any effect:
	// the job's file is untouched and the writer is not called (nil notify).
	// A plain replace asks the index first, off the jobs-home mutex: comparing a packed child's body
	// decodes it, and that work belongs nowhere near the root lock. A snapshot replaced between this
	// read and the skip check below is caught by the identity check there, which then writes normally.
	var match *JobSnapshot
	if reservation == nil && !onlyAbsent {
		match = s.matchingSnapshot(job)
	}
	prepared, preparedHome, err := s.prepareEnvelope(job, match != nil)
	if err != nil {
		return false, fmt.Errorf("job %s: %w", job.ID, err)
	}
	defer prepared.Discard() // a write that turns out not to be needed, or not in that folder
	lockStarted := time.Now()
	unlock := s.lockFor("envelope write " + job.Kind) // the hold includes the rename (and, unprepared, the write and its sync)
	lockWait := time.Since(lockStarted)
	committed := false
	defer unlock()
	// Only an earlier write of this same job that is still inside its file I/O is waited for.
	waitStarted := time.Now()
	if err := s.awaitSameFileLocked(job.ID); err != nil {
		return false, err
	}
	sameFileWait := time.Since(waitStarted)
	if err := s.authorizeKindMutationLocked(job.Kind, job.ID, nil); err != nil {
		return false, err
	}
	if err := s.checkEnvelopeAdmissionLocked(job.ID); err != nil {
		return false, err
	}
	if reservation != nil {
		// Lost-update guard: the control transition applies only to the job state it was built from.
		current, home, err := s.readRetainedLocked(job.ID, job.Kind)
		if err != nil {
			return false, err
		}
		if home != KindFolder(job.Kind) || !reflect.DeepEqual(current, reservation.expected) {
			return false, ErrFinalizationChanged
		}
	}
	if _, deleted := s.retired[job.ID]; deleted {
		return false, fmt.Errorf("job %s was deleted; stale owner cannot recreate it", job.ID)
	}
	home, err := s.uniqueLocked(job.ID, ".json", job.Kind)
	if err != nil {
		return false, err
	}
	if onlyAbsent && home != "" {
		return false, nil
	}
	if home != "" {
		// An ID names one retained job across both homes. A writer of a
		// different kind must not replace that owner's envelope, including
		// when the collision was discovered in the archived home.
		current, _, err := s.readRetainedLocked(job.ID, job.Kind)
		if err != nil {
			return false, fmt.Errorf("read retained job %s before replacement: %w", job.ID, err)
		}
		if current.Kind != job.Kind {
			return false, fmt.Errorf("job %s is retained for kind %q; kind %q cannot replace it", job.ID, current.Kind, job.Kind)
		}
	}
	// Rewriting the envelope the index already holds changes nothing: no file write, no
	// stamp move, no active-set or retained-scan churn, no change notice. The match read
	// before the lock must still be the published snapshot (a replacement makes it write
	// normally). Not while a failed write of this job is being re-read: the file may differ
	// from the index.
	_, rereading := s.rereads[job.ID]
	if reservation == nil && !onlyAbsent && home == KindFolder(job.Kind) && !rereading && match != nil && s.active[job.ID] == match {
		unchanged = true
		return false, nil
	}
	if onlyAbsent {
		if err := s.rejectOrphanSidecarsLocked(job.ID); err != nil {
			return false, err
		}
	}
	// Even an error can leave the replacement outcome uncertain.
	s.noteFinalizationMutationLocked(job.ID)
	s.noteRetainedChangeLocked(job.ID, job.Kind)
	var envelopeWrite, indexUpdate time.Duration
	*notify = func() {
		defer finish()
		s.changed(job.Kind, job.ID)
		if committed && report == nil {
			args := []any{"module", "jobs", "job_id", job.ID, "kind", job.Kind, "state", job.State, "cause", job.Cause, "bytes", bytes}
			if onlyAbsent && job.Kind == TrackedChildKind {
				args = append(args, "root_lock_wait_ms", lockWait.Milliseconds(), "same_file_wait_ms", sameFileWait.Milliseconds(),
					"envelope_write_ms", envelopeWrite.Milliseconds(), "index_update_ms", indexUpdate.Milliseconds())
			}
			s.log.Info("job file written", args...)
		}
	}
	attempted = true
	// A failed create could still have changed the inventory.
	if home == "" {
		s.inventoryVersion++
	}
	if homeArchived(home) {
		s.archiveRevision++
	}
	writeHome := home
	if writeHome == "" {
		writeHome = KindFolder(job.Kind)
	}
	if writeHome != preparedHome {
		prepared.Discard() // an archived job's envelope: written whole below, as before
		prepared = nil
	}
	writeStarted := time.Now()
	if err := s.writeEnvelopePreparedLocked(writeHome, job, reservation, nil, prepared); err != nil {
		return false, err
	}
	indexStarted := time.Now()
	envelopeWrite = indexStarted.Sub(writeStarted)
	if homeArchived(home) {
		s.indexRemoveLocked(job.ID, job.Kind)
	} else {
		s.indexPutLocked(job)
	}
	indexUpdate = time.Since(indexStarted)
	s.completeEnvelopeWriteLocked(job.ID)
	s.noteKindHint(job)
	committed = true
	if report != nil {
		*report = WriteReport{Committed: true, Bytes: bytes, LockWait: lockWait, SameFileWait: sameFileWait,
			EnvelopeWrite: envelopeWrite, IndexUpdate: indexUpdate}
	}
	return true, nil
}
