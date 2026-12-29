package jobfiles

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"
)

// PrepareAbsentJob freezes the exact envelope a caller can retain and compare
// against the file if a subsequent create fails part-way. The
// caller must keep the returned value and its body unchanged.
func PrepareAbsentJob(job Job) Job {
	now := time.Now().UTC()
	if job.CreatedAt.IsZero() {
		job.CreatedAt = now
	} else {
		job.CreatedAt = job.CreatedAt.UTC()
	}
	job.UpdatedAt = now
	job.Body = append([]byte(nil), job.Body...)
	// filestore indents the full envelope, including RawMessage. Normalize
	// before the caller saves the attempted value so a readback compares to
	// the precise representation that writer will publish.
	if raw, err := json.MarshalIndent(job, "", "  "); err == nil {
		var normalized Job
		if json.Unmarshal(raw, &normalized) == nil {
			return normalized
		}
	}
	return job
}

// CreateIfAbsent creates one exact prepared job only if no retained job has its
// id. Nothing else in the store matters to it: a write of another job is not a
// reason to refuse. A false attempted result proves the writer was not
// called; once attempted is true, an error or panic leaves the outcome
// uncertain and the caller must reconcile the original prepared envelope.
// Cancellation is checked immediately before the write; cancellation after
// that point does not replace the writer's actual outcome.
func (s *Store) CreateIfAbsent(ctx context.Context, prepared Job) (created, attempted bool, err error) {
	if ctx == nil {
		return false, false, errors.New("job creation requires a context")
	}
	if err = ctx.Err(); err != nil {
		return false, false, err
	}
	_, err = path(prepared.ID)
	if err != nil {
		return false, false, err
	}
	if prepared.Kind == "" || prepared.State == "" || prepared.CreatedAt.IsZero() || prepared.UpdatedAt.IsZero() {
		return false, false, errors.New("prepared job is missing its kind, state or timestamps")
	}
	finish, err := s.beginUse()
	if err != nil {
		return false, false, err
	}
	defer finish()
	prepared.Body = append([]byte(nil), prepared.Body...)
	if err = validateEnvelopeWrite(prepared); err != nil {
		return false, false, err
	}
	s.mu.Lock()
	defer func() {
		s.mu.Unlock()
		if attempted {
			s.changed(prepared.Kind, prepared.ID)
		}
		if created {
			s.log.Info("job file created after retained snapshot", "module", "jobs", "job_id", prepared.ID, "kind", prepared.Kind, "state", prepared.State)
		}
	}()
	if err = s.authorizeKindMutationLocked(prepared.Kind, prepared.ID, nil); err != nil {
		return false, false, err
	}
	if err = ctx.Err(); err != nil {
		return false, false, err
	}
	if err = s.checkEnvelopeAdmissionLocked(prepared.ID); err != nil {
		return false, false, err
	}
	if _, deleted := s.retired[prepared.ID]; deleted {
		return false, false, fmt.Errorf("job %s was deleted; stale owner cannot recreate it", prepared.ID)
	}
	home, err := s.uniqueLocked(prepared.ID, ".json", prepared.Kind)
	if err != nil {
		return false, false, err
	}
	if home != "" {
		return false, false, nil
	}
	if err = s.rejectOrphanSidecarsLocked(prepared.ID); err != nil {
		return false, false, err
	}
	if err = ctx.Err(); err != nil {
		return false, false, err
	}
	// Invalidate before I/O, including errors or a panic after publication.
	s.noteFinalizationMutationLocked(prepared.ID)
	s.noteRetainedChangeLocked(prepared.ID, prepared.Kind)
	s.inventoryVersion++
	attempted = true
	if err = s.writeEnvelopeLocked(KindFolder(prepared.Kind), prepared); err != nil {
		return false, true, fmt.Errorf("create job %s could not be confirmed: %w", prepared.ID, err)
	}
	s.indexPutLocked(prepared)
	s.completeEnvelopeWriteLocked(prepared.ID)
	created = true
	return true, true, nil
}
