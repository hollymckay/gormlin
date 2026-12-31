package jobfiles

import "fmt"

// CheckFreshIdentity checks both homes before an owner retains a newly minted
// ID. WriteIfAbsent repeats the check atomically when it creates the envelope.
func (s *Store) CheckFreshIdentity(id string) error {
	finish, err := s.beginUse()
	if err != nil {
		return err
	}
	defer finish()
	if _, err := path(id); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, retired := s.retired[id]; retired {
		return fmt.Errorf("job %s was deleted; its identity cannot be reused", id)
	}
	home, err := s.uniqueLocked(id, ".json", "")
	if err != nil {
		return err
	}
	if home != "" {
		return fmt.Errorf("job %s already has a retained envelope", id)
	}
	return s.rejectOrphanSidecarsLocked(id)
}

// rejectOrphanSidecarsLocked never removes or moves orphan evidence. Probe
// only this ID, even when offline preparation saved many unowned files.
func (s *Store) rejectOrphanSidecarsLocked(id string) error {
	for _, folder := range leftoverFolders {
		if present, err := s.layoutExists(folder); err != nil {
			return err
		} else if !present {
			continue
		}
		for _, ext := range leftoverExts {
			rel := folder + "/" + id + ext
			if present, err := s.layoutExists(rel); err != nil {
				return err
			} else if present {
				return fmt.Errorf("job %s has a leftover file at %s; preserve it for recovery", id, rel)
			}
		}
	}
	kinds, err := s.knownKinds(false)
	if err != nil {
		return err
	}
	for _, kind := range kinds {
		for _, ext := range Sidecars {
			home, err := s.uniqueInKind(id, ext, kind)
			if err != nil {
				return err
			}
			if home != "" {
				return fmt.Errorf("job %s has a retained %s sidecar without an envelope; preserve it for recovery", id, ext)
			}
		}
	}
	return nil
}
