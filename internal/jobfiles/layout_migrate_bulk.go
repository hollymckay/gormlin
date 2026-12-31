package jobfiles

import (
	"fmt"
	"os"
	"slices"
	"time"
)

// Keep the plan outside jobs/: renaming the active folder carries everything in it.
const (
	layoutPlanFile = "jobs-index/layout-migration.json"
	activeBulk     = ".jobs-bulk"
	archiveBulk    = Folder + "/.archive-bulk"
)

// layoutPlan is that record. A kind is "" when its flat folder is moved file by file.
type layoutPlan struct {
	ActiveKind  string   `json:"active_kind,omitempty"`  // jobs/ becomes jobs/<ActiveKind>
	ArchiveKind string   `json:"archive_kind,omitempty"` // jobs/archive/ becomes jobs/archive/<ArchiveKind>
	ArchiveDone bool     `json:"archive_done"`
	ActiveDone  bool     `json:"active_done"`
	Sort        []string `json:"sort"` // the folders moved whole, whose files of other kinds are still to be moved
}

func (p *layoutPlan) sortFolders() []string {
	var folders []string
	if p.ArchiveKind != "" {
		folders = append(folders, KindArchiveFolder(p.ArchiveKind))
	}
	if p.ActiveKind != "" {
		folders = append(folders, KindFolder(p.ActiveKind))
	}
	return folders
}

func (s *Store) readLayoutPlan() (*layoutPlan, error) {
	var plan layoutPlan
	err := s.files.ReadJSON(layoutPlanFile, &plan)
	if IsMissing(err) {
		return nil, s.requireAbsent(layoutPlanFile, activeBulk, archiveBulk)
	}
	if err != nil {
		return nil, err
	}
	for _, kind := range []string{plan.ActiveKind, plan.ArchiveKind} {
		if kind != "" {
			if err := checkKind(kind); err != nil {
				return nil, fmt.Errorf("%s: %w", layoutPlanFile, err)
			}
		}
	}
	if !slices.Equal(plan.Sort, plan.sortFolders()) {
		return nil, fmt.Errorf("%s: sort folders do not match the planned kinds", layoutPlanFile)
	}
	return &plan, nil
}

// planBulk picks, for each flat folder, the kind most of its envelopes have, when there are at least bulkMinimum
// of them and the folder has no kind folders yet. nil when both folders are moved file by file.
func (s *Store) planBulk(flat []flatFile, kindOf map[string]string) (*layoutPlan, error) {
	counts := [2]map[string]int{{}, {}}
	for _, f := range flat {
		if kind := kindOf[f.id]; f.ext == "" && kind != "" {
			side := 0
			if f.archived {
				side = 1
			}
			counts[side][kind]++
		}
	}
	pick := func(side int, folder string) (string, error) {
		best, most := "", 0
		for kind, n := range counts[side] {
			if n > most || (n == most && kind < best) {
				best, most = kind, n
			}
		}
		if most < bulkMinimum {
			return "", nil
		}
		abs, err := s.files.Path(folder)
		if err != nil {
			return "", err
		}
		entries, err := os.ReadDir(abs)
		if err != nil {
			return "", err
		}
		for _, entry := range entries {
			if entry.IsDir() && checkKind(entry.Name()) == nil {
				return "", nil
			}
		}
		return best, nil
	}
	active, err := pick(0, Folder)
	if err != nil {
		return nil, err
	}
	archive, err := pick(1, ArchiveFolder)
	if err != nil || active == "" && archive == "" {
		return nil, err
	}
	plan := &layoutPlan{ActiveKind: active, ArchiveKind: archive}
	plan.Sort = plan.sortFolders()
	return plan, s.files.WriteJSON(layoutPlanFile, plan)
}

// Complete each rename and checkpoint it before starting the next. Never fall
// back to a file listing: a failed step may have parked the entire home in tmp.
func (s *Store) runBulk(plan *layoutPlan, receipt *migrateReceipt) error {
	started := time.Now()
	// Older writers could proceed with the active rename even when saving
	// ArchiveDone failed. Finish carrying the archive back out first in that case.
	if plan.ActiveKind != "" && !plan.ActiveDone {
		staged, err := s.layoutExists(activeBulk)
		if err != nil {
			return err
		}
		placed, err := s.layoutExists(KindFolder(plan.ActiveKind))
		if err != nil {
			return err
		}
		if staged || placed {
			if err := s.moveActiveFolder(plan, receipt); err != nil {
				return err
			}
		}
	}
	if plan.ArchiveKind != "" && !plan.ArchiveDone {
		if err := s.bulkRename(ArchiveFolder, archiveBulk, KindArchiveFolder(plan.ArchiveKind)); err != nil {
			return err
		}
		plan.ArchiveDone = true
		if err := s.files.WriteJSON(layoutPlanFile, plan); err != nil {
			return err
		}
		receipt.bulk = append(receipt.bulk, ArchiveFolder+" -> "+KindArchiveFolder(plan.ArchiveKind))
	}
	if err := s.requireAbsent(archiveBulk); err != nil {
		return err
	}
	if plan.ActiveKind != "" && !plan.ActiveDone {
		if err := s.moveActiveFolder(plan, receipt); err != nil {
			return err
		}
	}
	for _, folder := range plan.Sort {
		abs, err := s.files.Path(folder)
		if err != nil {
			return err
		}
		info, err := os.Lstat(abs)
		if err != nil {
			return err
		}
		if !info.IsDir() {
			return fmt.Errorf("expected a moved folder at %s", folder)
		}
	}
	receipt.bulkMS = time.Since(started).Milliseconds()
	return s.requireAbsent(activeBulk, archiveBulk)
}

func (s *Store) moveActiveFolder(plan *layoutPlan, receipt *migrateReceipt) error {
	dest := KindFolder(plan.ActiveKind)
	if err := s.bulkRename(Folder, activeBulk, dest); err != nil {
		return err
	}
	// jobs/archive travels inside jobs/ and must be put back beside the kind folders.
	carried := dest + "/archive"
	if present, err := s.layoutExists(carried); err != nil {
		return err
	} else if present {
		if err := s.renameFolder(carried, ArchiveFolder); err != nil {
			return err
		}
	}
	plan.ActiveDone = true
	receipt.bulk = append(receipt.bulk, Folder+" -> "+dest)
	return s.files.WriteJSON(layoutPlanFile, plan)
}

// Resume at the exact step on disk, even if writing the checkpoint failed.
func (s *Store) bulkRename(folder, tmp, dest string) error {
	if staged, err := s.layoutExists(tmp); err != nil {
		return err
	} else if !staged {
		if done, err := s.layoutExists(dest); err != nil || done {
			return err
		}
		if err := s.renameFolder(folder, tmp); err != nil {
			return err
		}
	}
	return s.renameFolder(tmp, dest)
}

// A folder rename can fail briefly while another program has a file open.
func (s *Store) renameFolder(from, to string) error {
	if err := s.requireAbsent(to); err != nil {
		return err
	}
	var err error
	for attempt := 0; attempt < 6; attempt++ {
		if err = s.files.Move(from, to); err == nil {
			return nil
		}
		time.Sleep(time.Duration(20<<attempt) * time.Millisecond)
	}
	return fmt.Errorf("rename %s to %s: %w", from, to, err)
}

func (s *Store) requireAbsent(paths ...string) error {
	for _, path := range paths {
		if present, err := s.layoutExists(path); err != nil {
			return err
		} else if present {
			return fmt.Errorf("unexpected %s in jobs layout", path)
		}
	}
	return nil
}

// A stat failure is not evidence of absence. Do not follow a dangling link
// either when proving freshness or when checking a rename destination.
func (s *Store) layoutExists(rel string) (bool, error) {
	abs, err := s.files.Path(rel)
	if err != nil {
		return false, err
	}
	_, err = os.Lstat(abs)
	if IsMissing(err) {
		return false, nil
	}
	return err == nil, err
}
