package jobfiles

import (
	"fmt"
	"os"
	"sort"
)

// Sidecar extensions: files that belong to a job beside jobs/<kind>/<id>.json. They
// move, archive and delete with the job file, and a missing sidecar is not an
// error. Sidecars is the one declared list every lifecycle step follows.
const (
	// LogExt is the job's output log, jobs/<kind>/<id>.log.
	LogExt = ".log"
	// ReviewExt holds a DAG run's review changesets, jobs/dag/<run_id>.review.
	// It is deliberately not ".json": Store.List reads every jobs/<kind>/*.json as a
	// job envelope, and a review file is not one.
	ReviewExt = ".review"
	// DAGLogExportsExt holds the append-only index of a run's published logs.
	DAGLogExportsExt = ".logexports"
	// CommandActionsExt keeps a command job's durable control history.
	CommandActionsExt = ".actions"
	// HistoryExt is a goal's append-only history, jobs/goal/<id>.history (JSON lines).
	// Like the others it is not ".json", so no listing reads it as an envelope.
	HistoryExt = ".history"
	// ActiveTimeExt is a goal's saved active time, jobs/goal/<id>.activetime (goalruntime/active_time.go).
	ActiveTimeExt = ".activetime"
)

// Sidecars is every sidecar extension a job can carry.
var Sidecars = []string{LogExt, ReviewExt, DAGLogExportsExt, CommandActionsExt, HistoryExt, ActiveTimeExt}

func knownSidecar(ext string) error {
	for _, known := range Sidecars {
		if ext == known {
			return nil
		}
	}
	return fmt.Errorf("job sidecar %q is not a declared extension", ext)
}

// ListSidecars returns active-envelope ids with a sidecar in either home,
// sorted by name. Sidecar placement alone never changes review membership.
func (s *Store) ListSidecars(ext string) ([]string, error) {
	finish, err := s.beginUse()
	if err != nil {
		return nil, err
	}
	defer finish()
	if err := knownSidecar(ext); err != nil {
		return nil, err
	}
	ids, err := s.listSidecars(ext) // holds the mutex only to copy the set (index_sidecars.go)
	if err != nil {
		return nil, err
	}
	sort.Strings(ids)
	return ids, nil
}

// ReadSidecar decodes a job's sidecar into v, from its kind's active folder or, when
// the job is archived, from jobs/archive/<kind>/. A missing sidecar satisfies
// errors.Is(err, os.ErrNotExist). The read shares a gate with other readers
// through close. Decoding happens outside both that gate and the Jobs mutex.
func (s *Store) ReadSidecar(id, ext string, v any) error {
	finish, err := s.beginUse()
	if err != nil {
		return err
	}
	defer finish()
	if err := knownSidecar(ext); err != nil {
		return err
	}
	if _, err := path(id); err != nil {
		return err
	}
	return s.readSidecarUnlocked(id, ext, v)
}

// WriteSidecar replaces a job's sidecar with v, in the folder the job's file
// lives in: jobs/<kind>/, or jobs/archive/<kind>/ once archived. A job with no job file has
// no folder to keep the sidecar beside, so the write is refused. Holding mu
// keeps the folder choice and the write together against Archive.
func (s *Store) WriteSidecar(id, ext string, v any) error {
	finish, err := s.beginUse()
	if err != nil {
		return err
	}
	defer finish()
	if err := knownSidecar(ext); err != nil {
		return err
	}
	if _, err := path(id); err != nil {
		return err
	}
	// Drain matching readers before taking the Jobs mutex. Otherwise a run
	// of overlapping reads can keep the destination open for the entire
	// Windows replace budget and stall unrelated jobs behind it.
	gate := &s.sidecarHandles[placementStripe(id)]
	gate.Lock()
	defer gate.Unlock()
	defer s.lockFor("sidecar write " + ext)()
	if err := s.authorizeIDMutationLocked(id); err != nil {
		return err
	}
	rel, err := s.sidecarPathLocked(id, ext)
	if err != nil {
		return err
	}
	s.noteFinalizationMutationLocked(id)
	s.noteSidecarLocked(id, ext)
	return s.files.WriteJSON(rel, v)
}

// WithSidecarPath keeps a sidecar's placement stable throughout an owner
// operation that may write it. The callback must not call this Store or another
// kind owner.
func (s *Store) WithSidecarPath(id, ext string, use func(string) error) error {
	return s.withSidecarPath(id, ext, true, use)
}

// WithSidecarPathReadOnly is WithSidecarPath for a callback that only reads. It
// leaves a save of the job that is under way alone: counted as a change, a read
// of a run's status refused the ruling being saved on it (gormlin_bugs:779).
func (s *Store) WithSidecarPathReadOnly(id, ext string, use func(string) error) error {
	return s.withSidecarPath(id, ext, false, use)
}

func (s *Store) withSidecarPath(id, ext string, writes bool, use func(string) error) error {
	finish, err := s.beginUse()
	if err != nil {
		return err
	}
	defer finish()
	if err := knownSidecar(ext); err != nil {
		return err
	}
	if _, err := path(id); err != nil {
		return err
	}
	defer s.lockFor("sidecar use " + ext)()
	if err := s.authorizeIDMutationLocked(id); err != nil {
		return err
	}
	rel, err := s.sidecarPathLocked(id, ext)
	if err != nil {
		return err
	}
	abs, err := s.files.Path(rel)
	if err != nil {
		return err
	}
	if writes {
		s.noteFinalizationMutationLocked(id)
		s.noteSidecarLocked(id, ext)
	}
	return use(abs)
}

// jobFolderLocked names the folder holding id's envelope, looking in hint's folders first. The caller holds mu
// (or the id's placement lease).
func (s *Store) jobFolderLocked(id, hint string) (string, error) {
	folder, err := s.uniqueLocked(id, ".json", hint)
	if err != nil {
		return "", err
	}
	if folder == "" {
		return "", fmt.Errorf("job %s has no envelope; sidecars preserved for explicit recovery: %w", id, os.ErrNotExist)
	}
	return folder, nil
}
