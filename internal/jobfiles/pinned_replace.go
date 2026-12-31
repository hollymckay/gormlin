package jobfiles

import (
	"context"
	"errors"
	"fmt"
	"os"
	"reflect"
)

// ReplaceActiveIfUnchangedPinned ties the original exact replacement to a
// pin created before the attempt. The pin advances only for this attempt;
// later writes invalidate it even if their final bytes match again. A caller
// retains next and pin through an uncertain outcome. The notification slot
// is assigned before I/O and must be called outside owner locks even on panic.
func (s *Store) ReplaceActiveIfUnchangedPinned(ctx context.Context, expected, next Job, pin *FinalizationPin, notify *func()) (matched, attempted bool, err error) {
	return s.replaceRetainedIfUnchangedPinned(ctx, expected, next, false, pin, notify)
}

// ReplaceActiveIfUnchangedPinnedOwned reuses the caller's exact live wrapper
// lease. The caller must keep that same lease unreleased through the write,
// projection and acknowledgment; validation is not an independent hold.
func (s *Store) ReplaceActiveIfUnchangedPinnedOwned(ctx context.Context, expected, next Job, pin *FinalizationPin, lease *OwnerOperationLease, notify *func()) (matched, attempted bool, err error) {
	if lease == nil {
		if notify != nil {
			*notify = nil
		}
		return false, false, ErrFinalizationClosed
	}
	return s.replaceRetainedPinnedWithReader(ctx, expected, next, false, pin, notify, s.files.ReadJSON, lease)
}

// ReplaceActiveIfUnchangedPinnedKindOwned also requires the exact live kind
// operation and its wrapper-bound handoff. Its owner keeps all original
// resources through write, projection and acknowledgement.
func (s *Store) ReplaceActiveIfUnchangedPinnedKindOwned(ctx context.Context, expected, next Job, pin *FinalizationPin, lease *OwnerOperationLease, op *KindOperation, notify *func()) (matched, attempted bool, err error) {
	if lease == nil || op == nil {
		if notify != nil {
			*notify = nil
		}
		return false, false, ErrFinalizationClosed
	}
	return s.replaceRetainedPinnedWithKind(ctx, expected, next, false, pin, notify, s.files.ReadJSON, lease, op)
}

// ReplaceRetainedIfUnchangedPinned targets the explicitly selected retained
// home. It binds the exact original attempt to a pin obtained before I/O;
// archived jobs remain archived. A changed home is a no-effect mismatch.
func (s *Store) ReplaceRetainedIfUnchangedPinned(ctx context.Context, expected, next Job, archived bool, pin *FinalizationPin, notify *func()) (matched, attempted bool, err error) {
	return s.replaceRetainedIfUnchangedPinned(ctx, expected, next, archived, pin, notify)
}

func (s *Store) replaceRetainedIfUnchangedPinned(ctx context.Context, expected, next Job, archived bool, pin *FinalizationPin, notify *func()) (matched, attempted bool, err error) {
	return s.replaceRetainedPinnedWithReader(ctx, expected, next, archived, pin, notify, s.files.ReadJSON, nil)
}

func (s *Store) replaceRetainedPinnedWithReader(ctx context.Context, expected, next Job, archived bool, pin *FinalizationPin, notify *func(), read func(string, any) error, lease *OwnerOperationLease) (matched, attempted bool, err error) {
	return s.replaceRetainedPinnedWithKind(ctx, expected, next, archived, pin, notify, read, lease, nil)
}

func (s *Store) replaceRetainedPinnedWithKind(ctx context.Context, expected, next Job, archived bool, pin *FinalizationPin, notify *func(), read func(string, any) error, lease *OwnerOperationLease, op *KindOperation) (matched, attempted bool, err error) {
	if ctx == nil || notify == nil {
		return false, false, errors.New("pinned replacement requires a context and notification slot")
	}
	*notify = nil
	if err = ctx.Err(); err != nil {
		return false, false, err
	}
	done := ctx.Done()
	if expected.ID != next.ID || expected.Kind != next.Kind || expected.Owner != next.Owner || !expected.CreatedAt.Equal(next.CreatedAt) || expected.Kind == "" || next.State == "" || next.UpdatedAt.IsZero() {
		return false, false, errors.New("job replacement changes the retained identity")
	}
	if err = validateEnvelopeWrite(next); err != nil {
		return false, false, err
	}
	finishNotice, err := s.beginUse()
	if err != nil {
		return false, false, err
	}
	transferred := false
	defer func() {
		if !transferred {
			finishNotice()
		}
	}()
	if lease != nil {
		if err = lease.TryValidate(ctx, s, expected.ID); err != nil {
			return false, false, err
		}
	} else {
		finish, err := s.BeginOwnerOperation(ctx, expected.ID)
		if err != nil {
			return false, false, err
		}
		defer finish()
	}
	if err = pin.lockAttempt(ctx, s, expected.ID); err != nil {
		return false, false, err
	}
	committed := false
	cancellationCause := false
	var entry *envelopeWrite
	defer func() {
		if entry != nil && !attempted {
			entry.inFlight = false
			s.completeEnvelopeWriteLocked(expected.ID)
			s.uncertainRecoveryLocked(expected.ID)
		}
		pin.unlockAttempt(s)
		if cancellationCause {
			err = ctx.Err()
			if err == nil {
				err = context.Canceled
			}
		}
	}()
	if err = s.authorizeKindMutationLocked(expected.Kind, expected.ID, op); err != nil {
		return false, false, err
	}
	wantedHome := KindFolder(expected.Kind)
	if archived {
		wantedHome, err = s.uniqueInKind(expected.ID, ".json", expected.Kind)
		if err != nil || !homeArchived(wantedHome) {
			return false, false, err
		}
	}
	entry, err = s.installEnvelopeAttemptLocked(wantedHome, next, nil, pin)
	if err != nil {
		return false, false, err
	}
	entry.inFlight = true
	current, home, err := s.readPinnedPreimageOutsideRootLocked(expected.ID, expected.Kind, read)
	if errors.Is(err, os.ErrNotExist) {
		return false, false, nil
	}
	if err != nil {
		return false, false, err
	}
	if home != wantedHome || !reflect.DeepEqual(current, expected) {
		return false, false, nil
	}
	select {
	case <-done:
		cancellationCause = true
		return false, false, context.Canceled
	default:
	}
	if err = pin.advanceAttemptLocked(s); err != nil {
		return false, false, err
	}
	entry.revision = pin.revision
	next.Body = append([]byte(nil), next.Body...)
	s.noteRetainedChangeLocked(expected.ID, expected.Kind)
	if archived {
		s.archiveRevision++
	}
	*notify = func() {
		defer finishNotice()
		s.changed(expected.Kind, expected.ID)
		if committed {
			s.log.Info("job file replaced after exact comparison", "module", "jobs", "job_id", next.ID, "kind", next.Kind, "state", next.State, "cause", next.Cause)
		}
	}
	transferred = true
	attempted = true
	if err = s.writeInstalledEnvelopeOutsideRootLocked(entry); err != nil {
		return false, true, fmt.Errorf("replace job %s could not be confirmed: %w", expected.ID, err)
	}
	if archived {
		s.indexArchivedLocked(next)
	} else {
		s.indexPutLocked(next)
	}
	s.completeEnvelopeWriteLocked(expected.ID)
	committed = true
	return true, true, nil
}
