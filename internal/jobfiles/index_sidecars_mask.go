package jobfiles

// sidecarMaskLocked is which of its kind's homes (active, archive: flat or its month) hold id's sidecar of ext: the kind the index knows for id is
// looked at first, then every kind until one holds it. The caller holds mu.
func (s *Store) sidecarMaskLocked(id, ext string) (uint8, error) {
	kinds, err := s.knownKinds(false)
	if err != nil {
		return 0, err
	}
	if hint := s.kindHintLocked(id); hint != "" {
		kinds = append([]string{hint}, kinds...)
	}
	for _, kind := range kinds {
		var mask uint8
		for _, folder := range s.kindHomes(kind) {
			bit := homeActive
			if homeArchived(folder) {
				bit = homeArchive
			}
			ok, err := s.exists(folder + "/" + id + ext)
			if err != nil {
				return 0, err
			}
			if ok {
				mask |= bit
			}
		}
		if mask != 0 {
			return mask, nil
		}
	}
	return 0, nil
}
