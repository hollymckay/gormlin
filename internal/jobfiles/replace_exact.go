package jobfiles

import (
	"context"
	"errors"
	"fmt"
	"os"
	"reflect"
	"time"
)

// ReplaceActiveIfUnchanged replaces only the exact active envelope and reports
// changed views after releasing the job and placement owners.
func (s *Store) ReplaceActiveIfUnchanged(ctx context.Context, expected, next Job) (bool, error) {
	matched, _, notify, err := s.ReplaceActiveIfUnchangedDeferred(ctx, expected, PrepareActiveReplacement(next))
	if notify != nil {
		notify()
	}
	return matched, err
}

// PrepareActiveReplacement freezes the exact attempt before I/O, including its
// timestamp, so a caller can reconcile even when the write panics.
func PrepareActiveReplacement(next Job) Job {
	next.Body = append([]byte(nil), next.Body...)
	next.UpdatedAt = time.Now().UTC()
	return next
}

// ReplaceActiveIfUnchangedDeferred leaves notification to a composing owner so
// it can release its own locks first. Any returned notification must be called,
// including on an error. attempted is the exact stamped envelope submitted to
// the writer, or zero if no write was attempted; retain it for reconciliation.
func (s *Store) ReplaceActiveIfUnchangedDeferred(ctx context.Context, expected, next Job) (matched bool, attempted Job, notify func(), err error) {
	if expected.ID != next.ID || expected.Kind != next.Kind || expected.Owner != next.Owner || !expected.CreatedAt.Equal(next.CreatedAt) || expected.Kind == "" || next.State == "" || next.UpdatedAt.IsZero() {
		return false, Job{}, nil, fmt.Errorf("job replacement changes the retained identity")
	}
	if err = validateEnvelopeWrite(next); err != nil {
		return false, Job{}, nil, err
	}
	finishNotice, err := s.beginUse()
	if err != nil {
		return false, Job{}, nil, err
	}
	transferred := false
	defer func() {
		if !transferred {
			finishNotice()
		}
	}()
	finish, err := s.BeginOwnerOperation(ctx, expected.ID)
	if err != nil {
		if ctx.Err() != nil {
			return false, Job{}, nil, ctx.Err()
		}
		s.mu.Lock()
		_, retired := s.retired[expected.ID]
		s.mu.Unlock()
		if retired {
			return false, Job{}, nil, nil
		}
		return false, Job{}, nil, err
	}
	defer finish()
	s.mu.Lock()
	changed := false
	committed := false
	defer func() {
		s.mu.Unlock()
		if changed {
			transferred = true
			notify = func() {
				defer finishNotice()
				s.changed(expected.Kind, expected.ID)
				if committed {
					s.log.Info("job file replaced after exact comparison", "module", "jobs", "job_id", next.ID, "kind", next.Kind, "state", next.State, "cause", next.Cause)
				}
			}
		}
	}()
	if err = s.authorizeKindMutationLocked(expected.Kind, expected.ID, nil); err != nil {
		return false, Job{}, nil, err
	}
	current, home, err := s.readRetainedLocked(expected.ID, expected.Kind)
	if errors.Is(err, os.ErrNotExist) {
		if orphanErr := s.rejectOrphanSidecarsLocked(expected.ID); orphanErr != nil {
			return false, Job{}, nil, orphanErr
		}
		return false, Job{}, nil, nil
	}
	if err != nil {
		return false, Job{}, nil, err
	}
	if home != KindFolder(expected.Kind) || !reflect.DeepEqual(current, expected) {
		return false, Job{}, nil, nil
	}
	if err := ctx.Err(); err != nil {
		return false, Job{}, nil, err
	}
	if err := s.checkEnvelopeAdmissionLocked(expected.ID); err != nil {
		return false, Job{}, nil, err
	}
	next.Body = append([]byte(nil), next.Body...)
	attempted = next
	changed = true // a failed replacement may have an uncertain outcome
	s.noteFinalizationMutationLocked(expected.ID)
	s.noteRetainedChangeLocked(expected.ID, expected.Kind)
	if err := s.writeEnvelopeLocked(KindFolder(next.Kind), next); err != nil {
		return false, attempted, nil, fmt.Errorf("replace job %s could not be confirmed: %w", expected.ID, err)
	}
	s.indexPutLocked(next)
	s.completeEnvelopeWriteLocked(expected.ID)
	committed = true
	return true, attempted, nil, nil
}
