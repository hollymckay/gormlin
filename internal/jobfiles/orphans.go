package jobfiles

import (
	"fmt"
	"os"
	"sort"
	"strings"
)

// Neither folder can be mistaken for a kind. Keep each side distinct and
// the two roots small: only preparation and explicit leftover listing scan them.
func leftoverFolder(archived bool) string {
	if archived {
		return ArchiveFolder + "/.leftovers"
	}
	return Folder + "/.leftovers"
}

var leftoverFolders = []string{leftoverFolder(false), leftoverFolder(true)}

// OrphanSidecars records only names actually found, never invented job metadata.
type OrphanSidecars struct {
	ID    string
	Paths []string
}

// ListOrphanSidecars bounds the returned diagnostics; total reports all groups. A group is every leftover file of an
// id with no envelope in either home: sidecars and the .archived/.restored stamps (leftoverExts), so a stamp a
// person's hand delete left behind is visible here and goes with the group's Delete.
func (s *Store) ListOrphanSidecars(limit int) ([]OrphanSidecars, int, error) {
	finish, err := s.beginUse()
	if err != nil {
		return nil, 0, err
	}
	defer finish()
	if limit < 1 || limit > 500 {
		return nil, 0, fmt.Errorf("orphan sidecar limit must be 1..500")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	folders, err := s.orphanFoldersLocked()
	if err != nil {
		return nil, 0, err
	}
	// One directory read per home, not a root refresh per unknown ID.
	// filestore.List excludes directories, including command journals.
	owners := map[string]bool{}
	groups := map[string][]string{}
	for _, folder := range folders {
		abs, err := s.files.Path(folder)
		if err != nil {
			return nil, 0, err
		}
		entries, err := os.ReadDir(abs)
		if IsMissing(err) {
			continue
		}
		if err != nil {
			return nil, 0, err
		}
		for _, entry := range entries {
			f, ok := flatEntry(layoutDir{folder: folder}, entry)
			if !ok {
				continue
			}
			if f.ext == "" {
				owners[strings.ToLower(f.id)] = true
			} else if !owners[strings.ToLower(f.id)] {
				groups[f.id] = append(groups[f.id], flatRel(f))
			}
		}
	}
	ids := make([]string, 0, len(groups))
	for id := range groups {
		if !owners[strings.ToLower(id)] {
			ids = append(ids, id)
		}
	}
	sort.Strings(ids)
	total := len(ids)
	if len(ids) > limit {
		ids = ids[:limit]
	}
	rows := make([]OrphanSidecars, 0, len(ids))
	for _, id := range ids {
		sort.Strings(groups[id])
		rows = append(rows, OrphanSidecars{ID: id, Paths: groups[id]})
	}
	return rows, total, nil
}

func (s *Store) orphanFoldersLocked() ([]string, error) {
	kinds, err := s.knownKinds(true)
	if err != nil {
		return nil, err
	}
	var folders []string
	for _, kind := range kinds {
		folders = append(folders, s.kindHomes(kind)...)
	}
	return append(folders, leftoverFolders...), nil
}

// DeleteOrphanSidecars is only called by an explicit Delete naming this id.
// It rechecks absence of both envelopes under the same placement lock.
func (s *Store) DeleteOrphanSidecars(id, by string) error {
	var notify func()
	defer func() {
		if notify != nil {
			notify()
		}
	}()
	return s.DeleteOrphanSidecarsDeferred(id, by, &notify)
}

// DeleteOrphanSidecarsDeferred excludes owner work for the exact identity.
// The caller must invoke the notification outside its own locks, including
// during panic unwind. A nil slot means that no removal was attempted.
func (s *Store) DeleteOrphanSidecarsDeferred(id, by string, notify *func()) error {
	if notify == nil {
		return fmt.Errorf("orphan deletion requires a notification slot")
	}
	*notify = nil
	finish, err := s.beginUse()
	if err != nil {
		return err
	}
	transferred := false
	defer func() {
		if !transferred {
			finish()
		}
	}()
	if _, err := path(id); err != nil {
		return err
	}
	lease, err := s.BeginPlacement(id)
	if err != nil {
		return err
	}
	defer lease.Release()
	s.mu.Lock()
	completed := false
	var removedPaths []string
	defer func() {
		s.mu.Unlock()
	}()
	if len(s.kindFences) != 0 {
		return fmt.Errorf("orphan %s has no retained kind; its owner cannot be verified while a kind fence is active", id)
	}
	home, err := s.uniqueLocked(id, ".json", "")
	if err != nil {
		return err
	}
	if home != "" {
		return fmt.Errorf("job %s has an envelope; use normal job deletion", id)
	}
	folders, err := s.orphanFoldersLocked()
	if err != nil {
		return err
	}
	*notify = func() {
		defer finish()
		s.changed("", id)
		for _, rel := range removedPaths {
			s.log.Info("orphan job sidecar removed by explicit action", "module", "jobs", "job_id", id, "path", rel, "by", by, "kind_known", false)
		}
		if completed {
			s.log.Info("orphan sidecar deletion complete", "module", "jobs", "job_id", id, "removed", len(removedPaths), "by", by, "kind_known", false)
		}
	}
	transferred = true
	s.noteFinalizationMutationLocked(id)
	s.noteSidecarsLocked(id)
	for _, folder := range folders {
		for _, ext := range leftoverExts {
			rel := folder + "/" + id + ext
			exists, err := s.exists(rel)
			if err != nil {
				return err
			}
			if !exists {
				continue
			}
			if err := s.removeSidecar(rel, ext); err != nil {
				return fmt.Errorf("orphan sidecar deletion partially completed; retry %s: %w", id, err)
			}
			removedPaths = append(removedPaths, rel)
		}
	}
	completed = true
	return nil
}
