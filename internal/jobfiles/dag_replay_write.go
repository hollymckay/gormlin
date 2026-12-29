package jobfiles

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"time"
)

func (s *Store) createDAGReplay(ctx context.Context, job Job, slot *DAGReplayBegin) (created, attempted bool, err error) {
	if err = validateEnvelopeWrite(job); err != nil {
		return
	}
	finish, err := s.beginUse()
	if err != nil {
		return false, false, err
	}
	defer finish()
	defer func() {
		if attempted {
			s.changed(DAGReplayKind, job.ID)
		}
	}()
	defer s.logDAGReplayIO(job.ID, "create_intent", time.Now(), &err)
	lease, err := s.tryBeginPlacement(job.ID)
	if err != nil {
		return false, false, err
	}
	defer lease.Release()
	s.mu.Lock()
	defer s.mu.Unlock()
	if err = ctx.Err(); err != nil {
		return
	}
	if err = s.checkEnvelopeAdmissionLocked(job.ID); err != nil {
		return
	}
	if _, retired := s.retired[job.ID]; retired {
		return false, false, errReplayRetired
	}
	var home string
	home, err = s.uniqueLocked(job.ID, ".json", job.Kind)
	if err != nil {
		return
	}
	if home != "" {
		return false, false, errReplayPlacedFirst
	}
	if err = s.rejectOrphanSidecarsLocked(job.ID); err != nil {
		return
	}
	if err = ctx.Err(); err != nil {
		return
	}
	s.noteFinalizationMutationLocked(job.ID)
	s.noteRetainedChangeLocked(job.ID, job.Kind)
	s.inventoryVersion++
	entry, err := s.installEnvelopeAttemptLocked(KindFolder(job.Kind), job, nil, nil)
	if err != nil {
		return false, false, err
	}
	entry.inFlight = true
	slot.Attempted, attempted = true, true
	err = errWritePanicked
	if err = s.writeInstalledEnvelopeOutsideRootLocked(entry); err != nil {
		return false, true, fmt.Errorf("DAG command intent write for %s: %w", job.ID, err)
	}
	s.indexPutLocked(job)
	s.completeEnvelopeWriteLocked(job.ID)
	slot.Created, created = true, true
	return
}

// CompleteDAGReplay settles only the exact original intent. The completion
// slot is published before I/O; an error or panic after that point must be
// reconciled against that exact attempted envelope, never by rerunning an effect.
func (s *Store) CompleteDAGReplay(ctx context.Context, expected Job, result DAGReplayResult, slot *DAGReplayCompletion) (err error) {
	if ctx == nil || slot == nil {
		return errors.New("DAG replay completion requires a context and owner slot")
	}
	*slot = DAGReplayCompletion{}
	r, err := validateDAGReplayRecord(expected)
	if err != nil || r.Phase != "intent" {
		return ErrDAGReplayUnconfirmed
	}
	if r.Generation == ^uint64(0) {
		return ErrDAGReplayUnconfirmed
	}
	r.Generation++
	if len(result.CanonicalResult) == 0 || len(result.CanonicalResult) > 16<<10 || !json.Valid(result.CanonicalResult) {
		return errors.New("DAG replay result exceeds its canonical bounds")
	}
	r.Phase = "result"
	if result.Refused {
		r.Phase = "refusal"
	}
	r.CanonicalResult = bytes.Clone(result.CanonicalResult)
	body, err := json.Marshal(r)
	if err != nil {
		return err
	}
	next := cloneJob(expected)
	next.Body, next.State = body, StateDone
	next, err = prepareDAGReplayReplacement(next)
	if err != nil {
		return err
	}
	return s.replaceDAGReplay(ctx, expected, next, slot)
}

// The filestore indents raw JSON while writing. Freeze exactly the envelope
// readback will produce before exposing it as an attempted CAS preimage.
func prepareDAGReplayReplacement(job Job) (Job, error) {
	job = PrepareActiveReplacement(job)
	raw, err := json.MarshalIndent(job, "", "  ")
	if err != nil {
		return Job{}, err
	}
	var normalized Job
	if err = json.Unmarshal(raw, &normalized); err != nil {
		return Job{}, err
	}
	return normalized, nil
}

// replaceDAGReplay compares and replaces the exact preimage. It publishes the
// attempted envelope before I/O, retaining uncertainty through panic/error.
func (s *Store) replaceDAGReplay(ctx context.Context, expected, next Job, slot *DAGReplayCompletion) (err error) {
	if err = validateEnvelopeWrite(next); err != nil {
		return err
	}
	finish, err := s.beginUse()
	if err != nil {
		return err
	}
	defer finish()
	defer func() {
		if slot.Attempted.ID != "" {
			s.changed(DAGReplayKind, next.ID)
		}
	}()
	defer s.logDAGReplayIO(expected.ID, "replace", time.Now(), &err)
	if err = ctx.Err(); err != nil {
		return err
	}
	lease, err := s.tryBeginPlacement(expected.ID)
	if err != nil {
		return err
	}
	defer lease.Release()
	current, home, err := lease.readRetained()
	if err != nil {
		return err
	}
	if home != KindFolder(expected.Kind) || !reflect.DeepEqual(current, expected) {
		return ErrFinalizationChanged
	}
	// The lease holds placement and excludes another replay replacement. A
	// generic writer cannot replace the replay kind, so the comparison stays exact.
	s.mu.Lock()
	defer s.mu.Unlock()
	if err = ctx.Err(); err != nil {
		return err
	}
	if err = s.checkEnvelopeAdmissionLocked(expected.ID); err != nil {
		return err
	}
	s.noteFinalizationMutationLocked(expected.ID)
	s.noteRetainedChangeLocked(expected.ID, expected.Kind)
	s.inventoryVersion++
	entry, err := s.installEnvelopeAttemptLocked(home, next, nil, nil)
	if err != nil {
		return err
	}
	entry.inFlight = true
	slot.Attempted = cloneJob(next)
	err = errWritePanicked
	if err = s.writeInstalledEnvelopeOutsideRootLocked(entry); err != nil {
		return fmt.Errorf("DAG command result write for %s: %w", expected.ID, err)
	}
	s.indexPutLocked(next)
	s.completeEnvelopeWriteLocked(next.ID)
	slot.Committed = true
	return nil
}
