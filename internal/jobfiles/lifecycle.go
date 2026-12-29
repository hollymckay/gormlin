package jobfiles

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"reflect"
	"time"
)

// sweepActor is the 'by' the storage sweep passes for its unattended deletes (conversation.StorageSweepActor;
// jobfiles cannot import conversation).
const sweepActor = "storage sweep"

// ArchiveFolder holds archived jobs, one folder per kind (KindArchiveFolder) and in it one per month
// (KindArchiveMonthFolder): out of the active view, kept on disk, read on demand by the Archived view.
const ArchiveFolder = Folder + "/archive"

// LogPath is the data-root-relative output log of a job, wherever it lives.
func (s *Store) LogPath(id string) (string, error) {
	finish, err := s.beginUse()
	if err != nil {
		return "", err
	}
	defer finish()
	if _, err := path(id); err != nil {
		return "", err
	}
	defer s.lockFor("output log placement")()
	return s.sidecarPathLocked(id, LogExt)
}

// refuseLive names why a running or held job cannot leave the active view:
// it still has a worker, which must be stopped first.
func refuseLive(job Job, action string) error {
	if job.State == StateRunning || job.State == StateHeld {
		return fmt.Errorf("job %s is still %s; stop it before it can be %s", job.ID, job.State, action)
	}
	return nil
}

// Archive moves the job's file and every sidecar into jobs/archive/<kind>/<YYYY-MM>/, the month of its last
// activity (JobArchiveMonth).
func (s *Store) Archive(id string) error { return s.place(id, true) }

// Unarchive is also a retry: reconcile both homes even if the envelope moved.
func (s *Store) Unarchive(id string) error { return s.place(id, false) }

func (s *Store) place(id string, archive bool) error {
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
	notify, err = lease.Move(archive)
	return err
}

func (s *Store) placeDeferred(id string, archive bool) (notify func(), result error) {
	finish, err := s.beginUse()
	if err != nil {
		return nil, err
	}
	site := "job placement into the active folder"
	if archive {
		site = "job placement into the archive"
	}
	unlock := s.lockFor(site) // the hold includes the envelope read and every file move
	changed, kind, to := false, "", ""
	completed := false
	defer func() {
		if changed {
			s.indexAfterMoveLocked(id, kind, to, completed)
			s.noteSidecarsLocked(id)
			s.inventoryVersion++
			s.archiveRevision++
		}
		unlock()
		if changed {
			notify = func() {
				defer finish()
				s.changed(kind, id)
				if completed {
					s.log.Info("job placement completed", "module", "jobs", "job_id", id, "kind", kind, "folder", to)
				}
			}
		} else {
			finish()
		}
	}()
	job, from, err := s.readRetainedLocked(id, s.kindHintLocked(id))
	if err != nil {
		return nil, err
	}
	if err := s.authorizeKindMutationLocked(job.Kind, id, nil); err != nil {
		return nil, err
	}
	if err := refuseLive(job, "moved"); err != nil {
		return nil, err
	}
	to = KindFolder(job.Kind)
	var archivedAt time.Time
	if archive {
		to = from
		if !homeArchived(from) { // a repeat of an archive that finished leaves the job in its month
			archivedAt = s.nowLocked()
			month := JobArchiveMonth(job, archivedAt)
			to = KindArchiveMonthFolder(job.Kind, month)
			if err := s.prepareArchiveMonth(job.Kind, id, month); err != nil {
				return nil, fmt.Errorf("prepare archive folder for job %s: %w", id, err)
			}
		}
	}
	if !archive && homeArchived(from) {
		if err := s.writeRestoreStampLocked(job.Kind, id); err != nil {
			s.log.Warn("job restore stamp write failed", "module", "jobs", "job_id", id, "cause", err.Error(), "effect", "restore stopped before any files moved")
			return nil, fmt.Errorf("restore job %s: %w: %w", id, ErrRestoreStampWrite, err)
		}
	}
	// Partial progress is visible even on failure; invalidate every affected view.
	changed, kind = true, job.Kind
	s.noteFinalizationMutationLocked(id)
	s.noteRetainedChangeLocked(id, kind)
	// Every step from here can move the envelope; a read that looks meanwhile must retry, not answer (placement_generation.go).
	// This defer runs before the one above releases the lock: the "still" it publishes must be the last word on the move.
	s.beginPlacementMove(id)
	defer s.endPlacementMove(id)
	for _, ext := range Sidecars {
		home, err := s.uniqueInKind(id, ext, job.Kind)
		if err != nil {
			return nil, err
		}
		if home != "" && home != to {
			if err := s.files.Move(home+"/"+id+ext, to+"/"+id+ext); err != nil {
				return nil, fmt.Errorf("move job %s %s (retry to finish): %w", id, ext, err)
			}
		}
	}
	// The envelope is the final placement anchor, never an intent ledger. Going into the archive it is
	// preceded by the archive stamp, so the envelope only ever lands beside a stamp of this very move.
	if from != to {
		if archive {
			if err := s.writeArchiveStampLocked(to, id, archivedAt); err != nil {
				return nil, fmt.Errorf("record when job %s was archived (sidecars moved, envelope kept; retry): %w", id, err)
			}
		}
		if err := s.files.Move(from+"/"+id+".json", to+"/"+id+".json"); err != nil {
			return nil, fmt.Errorf("move job %s envelope (sidecars preserved; retry): %w", id, err)
		}
	}
	if !archive {
		// Back in the active view: it is no longer archived, so its archive time goes. A failure here is
		// harmless to the job (only an archived envelope's stamp is read) and the next archive overwrites it.
		for _, home := range s.idArchiveHomes(job.Kind, id) {
			if err := s.removeArchiveStampLocked(home, id); err != nil {
				s.log.Warn("job unarchived but its archive stamp was not removed", "module", "jobs", "job_id", id, "folder", home,
					"cause", err.Error(), "effect", "the stamp is ignored while the job is active")
			}
		}
		s.forgetArchived(job.Kind, id)
	} else {
		s.removeRestoreStampLocked(job.Kind, id, "archive")
	}
	completed = true
	return nil, nil
}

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
			if completed {
				s.indexRemoveLocked(id, kind)
			} else {
				if kind == TrackedDAGKind {
					s.dagSummaryUncertainLocked(id, "job delete partially completed")
				}
				s.dropIndexLocked("job delete partially completed")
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
	homes := s.idHomes(job.Kind, id)
	for _, ext := range Sidecars {
		for _, home := range homes {
			rel := home + "/" + id + ext
			var err error
			if ext == CommandActionsExt {
				var abs string
				abs, err = s.files.Path(rel)
				if err == nil {
					err = os.RemoveAll(abs)
				}
			} else {
				err = s.files.Remove(rel)
			}
			if err != nil {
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
	s.forgetArchived(job.Kind, id)
	if s.retired == nil {
		s.retired = make(map[string]struct{})
	}
	s.retired[id] = struct{}{}
	completed = true
	return nil
}
