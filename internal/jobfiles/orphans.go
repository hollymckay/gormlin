package jobfiles

import (
	"fmt"
	"sort"
	"strings"
)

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
	kinds, err := s.knownKinds(true)
	if err != nil {
		return nil, 0, err
	}
	homes := make(map[string][]string, len(kinds))
	for _, kind := range kinds {
		homes[kind] = s.kindHomes(kind) // active, flat archive and each month folder
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	groups := map[string][]string{}
	for _, kind := range kinds {
		for _, folder := range homes[kind] {
			for _, ext := range leftoverExts {
				names, err := s.files.List(folder, ext)
				if err != nil {
					return nil, 0, err
				}
				for _, name := range names {
					id := strings.TrimSuffix(name, ext)
					if !validID.MatchString(id) {
						continue
					}
					placed, err := s.envelopeHomeOf(kind, id)
					if err != nil {
						return nil, 0, err
					}
					if !placed {
						groups[id] = append(groups[id], folder+"/"+name)
					}
				}
			}
		}
	}
	ids := make([]string, 0, len(groups))
	for id := range groups {
		ids = append(ids, id)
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

// envelopeHomeOf reports whether kind has an envelope of id in any of its homes (active, flat archive, its month).
func (s *Store) envelopeHomeOf(kind, id string) (bool, error) {
	for _, home := range s.idHomes(kind, id) {
		if ok, err := s.exists(home + "/" + id + ".json"); err != nil || ok {
			return ok, err
		}
	}
	return false, nil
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
	kinds, err := s.knownKinds(true)
	if err != nil {
		return err
	}
	var folders []string
	for _, kind := range kinds {
		folders = append(folders, s.kindHomes(kind)...)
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
			if err := s.files.Remove(rel); err != nil {
				return fmt.Errorf("orphan sidecar deletion partially completed; retry %s: %w", id, err)
			}
			removedPaths = append(removedPaths, rel)
		}
	}
	completed = true
	return nil
}
