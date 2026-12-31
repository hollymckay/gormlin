package jobfiles

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"reflect"
)

// Delete removes sidecars first from both homes, then the envelope. The
// retained envelope makes any partial deletion discoverable and retryable.
func (s *Store) Delete(id, by string) error { return s.deleteRetained(id, by, nil, nil) }

// DeleteIfUnchanged removes the exact envelope verified by the kind owner.
// The comparison and removal share the placement lock with every job write.
func (s *Store) DeleteIfUnchanged(expected Job, by string) error {
	return s.deleteRetained(expected.ID, by, &expected, nil)
}

func (s *Store) deleteRetained(id, by string, expected *Job, gate *archiveGate) error {
	lease, err := s.BeginPlacement(id)
	if err != nil {
		return err
	}
	var notify func()
	defer func() {
		lease.Release()
		if notify != nil {
			notify()
		}
	}()
	err = s.deleteRetainedSlot(id, by, expected, gate, &notify)
	return err
}

// deleteRetainedDeferred returns the invalidation to its caller so an outer
// identity fence can release its lock before invoking the state sink.
func (s *Store) deleteRetainedDeferred(id, by string, expected *Job, gate *archiveGate) (notify func(), result error) {
	result = s.deleteRetainedSlot(id, by, expected, gate, &notify)
	return notify, result
}

// deleteRetainedSlot publishes the notification into the caller's own slot
// before I/O, so the direct Delete wrapper can flush it during panic unwind.
func (s *Store) deleteRetainedSlot(id, by string, expected *Job, gate *archiveGate, notify *func()) (result error) {
	finish, err := s.beginUse()
	if err != nil {
		return err
	}
	unlock := s.lockFor("job delete") // the hold includes the envelope read and every file removal
	changed, kind := false, ""
	completed, title := false, ""
	defer func() {
		if changed {
			delete(s.rereads, id)
			if completed {
				s.indexRemoveLocked(id, kind)
			} else {
				if kind == TrackedDAGKind {
					s.dagSummaryUncertainLocked(id, "job delete partially completed")
				}
				s.dropIndexLocked(id, "job delete partially completed")
			}
			s.noteSidecarsLocked(id)
			s.inventoryVersion++
			s.archiveRevision++
		}
		unlock()
		if !changed {
			finish()
		}
	}()
	hint := s.kindHintLocked(id)
	if expected != nil {
		hint = expected.Kind
	}
	job, folder, err := s.readRetainedLocked(id, hint)
	if err != nil {
		return err
	}
	if err := s.authorizeKindMutationLocked(job.Kind, id, nil); err != nil {
		return err
	}
	if expected != nil && !reflect.DeepEqual(job, *expected) {
		return fmt.Errorf("job %s changed while its retained result was checked; retry deletion", id)
	}
	if err := gate.check(s, job, folder); err != nil { // decided here, under the lock that places the job
		return err
	}
	if err := refuseLive(job, "deleted"); err != nil {
		return err
	}
	if err := refuseRetainedResources(job); err != nil {
		return err
	}
	changed, kind = true, job.Kind
	title = job.Title
	reservedBytes, reservedChunks := reservedOutput(job)
	*notify = func() {
		defer finish()
		s.changed(kind, id)
		if completed {
			// A storage sweep deletes thousands of finished command jobs in one pass and logs one INFO summary
			// ('storage sweep: finished commands deleted'); its per-job lines are DEBUG so the first pass after
			// the command-job ruling (gormlin:199, ~17k archived jobs) does not write 17k INFO lines.
			level := slog.LevelInfo
			if by == sweepActor {
				level = slog.LevelDebug
			}
			s.log.Log(context.Background(), level, "job deleted", "module", "jobs", "job_id", id, "kind", kind, "title", title, "by", by,
				"output_reserved_bytes", reservedBytes, "output_reserved_chunks", reservedChunks)
		}
	}
	s.noteFinalizationMutationLocked(id)
	s.noteRetainedChangeLocked(id, kind)
	// The envelope disappears below; a read that looks meanwhile must retry, not answer (placement_generation.go).
	// This defer runs before the one above releases the lock: the "still" it publishes must be the last word.
	s.beginPlacementMove(id)
	defer s.endPlacementMove(id)
	homes := s.kindHomes(job.Kind)
	for _, ext := range Sidecars {
		for _, home := range homes {
			rel := home + "/" + id + ext
			if err := s.removeSidecar(rel, ext); err != nil {
				return fmt.Errorf("delete job %s %s partially completed; envelope kept for retry: %w", id, ext, err)
			}
		}
	}
	if err := s.files.Remove(folder + "/" + id + ".json"); err != nil {
		return fmt.Errorf("delete job %s envelope (sidecars removed; retry): %w", id, err)
	}
	// The archive stamp goes last, so an envelope that could not be removed keeps the time its next delete is decided by.
	// A stamp that cannot be removed is a 40-byte leftover of a job that is gone.
	for _, home := range homes[1:] {
		if err := s.removeArchiveStampLocked(home, id); err != nil {
			s.log.Warn("job deleted but its archive stamp was not removed", "module", "jobs", "job_id", id, "cause", err.Error(), "effect", "a leftover file of 40 bytes in "+home)
		}
	}
	s.removeRestoreStampLocked(job.Kind, id, "delete")

	if s.retired == nil {
		s.retired = make(map[string]struct{})
	}
	s.retired[id] = struct{}{}
	completed = true
	return nil
}

// Command actions are a directory of journal files, also when orphaned.
func (s *Store) removeSidecar(rel, ext string) error {
	if ext != CommandActionsExt {
		return s.files.Remove(rel)
	}
	abs, err := s.files.Path(rel)
	if err != nil {
		return err
	}
	return os.RemoveAll(abs)
}
