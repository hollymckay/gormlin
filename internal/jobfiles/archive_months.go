package jobfiles

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sync"
	"time"

	"github.com/jeffpierce/gormlin/internal/filestore"
)

// The month index covers jobs/archive/<kind>/<YYYY-MM>/ (gormlin:198). Flat
// archives remain readable until offline preparation files them.
var monthFolderName = regexp.MustCompile(`^[0-9]{4}-(0[1-9]|1[0-2])$`)

// IsArchiveMonth reports whether name is a month folder name, YYYY-MM.
func IsArchiveMonth(name string) bool { return monthFolderName.MatchString(name) }

// MonthOf is the month folder name of t in local time: what a person sees in their calendar.
func MonthOf(t time.Time) string { return t.Local().Format("2006-01") }

// JobArchiveMonth is the month of the last activity, or the archive time if unknown.
func JobArchiveMonth(job Job, fallback time.Time) string {
	if !job.UpdatedAt.IsZero() {
		return MonthOf(job.UpdatedAt)
	}
	return MonthOf(fallback)
}

// KindArchiveMonthFolder is the folder that holds kind's jobs archived under month: jobs/archive/<kind>/<YYYY-MM>.
func KindArchiveMonthFolder(kind, month string) string { return KindArchiveFolder(kind) + "/" + month }

// Cache only folder names. Exact lookups probe this ID in each month; a
// restart never enumerates every archived job to answer the first lookup.
type archiveMonths struct {
	mu      sync.Mutex
	folders map[string][]string // immutable under readers, replaced at publication
}

// KindArchiveFolders lists the flat and monthly archive folders for file-only readers.
func KindArchiveFolders(root, kind string) ([]string, error) {
	months, err := archiveMonthNames(root, kind)
	if err != nil {
		return nil, err
	}
	folders := []string{KindArchiveFolder(kind)}
	for _, month := range months {
		folders = append(folders, KindArchiveMonthFolder(kind, month))
	}
	return folders, nil
}

func archiveMonthNames(root, kind string) ([]string, error) {
	if err := checkKind(kind); err != nil {
		return nil, err
	}
	entries, err := os.ReadDir(filepath.Join(root, filepath.FromSlash(KindArchiveFolder(kind))))
	if IsMissing(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var names []string
	for _, entry := range entries {
		if entry.IsDir() && IsArchiveMonth(entry.Name()) {
			names = append(names, entry.Name())
		}
	}
	return names, nil
}

const archiveCalendar = "jobs-index/months.json"

// BeginRecoveryPreparation runs only with the offline writer claim. Listing
// a flat archive to find its month folders can itself cost thousands of file
// names. Do that here, not once per process or per retained exact lookup.
func BeginRecoveryPreparation(files *filestore.Store) error {
	if err := files.WriteJSON(legacyMarker, true); err != nil {
		return err
	}
	folders := make(map[string][]string)
	kinds, err := listKindFolders(&Store{files: files})
	if err != nil {
		return err
	}
	for _, kind := range kinds {
		folders[kind], err = KindArchiveFolders(files.Root(), kind)
		if err != nil {
			return err
		}
	}
	return files.WriteJSON(archiveCalendar, folders)
}

func (s *Store) readArchiveMonthsAtOpen(kinds []string) error {
	m := &s.months
	err := s.files.ReadJSON(archiveCalendar, &m.folders)
	if IsMissing(err) {
		for _, kind := range kinds {
			exists, err := s.exists(KindArchiveFolder(kind))
			if err != nil {
				return err
			}
			if exists {
				return fmt.Errorf("missing archive calendar; close Gormlin and run gormlin --prepare-job-recovery for this profile")
			}
		}
		// Commit the empty calendar before the first archive can create a
		// kind folder. A crash after mkdir must not look like a legacy root.
		m.folders = make(map[string][]string)
		return s.files.WriteJSON(archiveCalendar, m.folders)
	}
	if err != nil {
		return err
	}
	if m.folders == nil {
		return fmt.Errorf("invalid archive calendar: %s", archiveCalendar)
	}
	for kind, homes := range m.folders {
		if checkKind(kind) != nil || len(homes) == 0 || homes[0] != KindArchiveFolder(kind) {
			return fmt.Errorf("invalid archive calendar for %q", kind)
		}
		for _, home := range homes[1:] {
			month := filepath.Base(home)
			if !IsArchiveMonth(month) || home != KindArchiveMonthFolder(kind, month) {
				return fmt.Errorf("invalid archive month %q for %s", home, kind)
			}
		}
	}
	return nil
}

func (s *Store) archiveHomes(kind string) []string {
	m := &s.months
	m.mu.Lock()
	defer m.mu.Unlock()
	if homes := m.folders[kind]; homes != nil {
		return homes
	}
	return []string{KindArchiveFolder(kind)}
}
func (s *Store) kindHomes(kind string) []string {
	return append([]string{KindFolder(kind)}, s.archiveHomes(kind)...)
}

// Publish a new month before placement can move anything into it. An empty
// folder left after a crash contains no jobs; a retry reuses it.
func (s *Store) prepareArchiveMonth(kind, month string) error {
	if !IsArchiveMonth(month) {
		return fmt.Errorf("invalid archive month %q", month)
	}
	m := &s.months
	m.mu.Lock()
	defer m.mu.Unlock()
	home := KindArchiveMonthFolder(kind, month)
	dir, err := s.files.Path(home)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	old := m.folders[kind]
	if slices.Contains(old, home) {
		return nil
	}
	homes := slices.Clone(old)
	if len(homes) == 0 {
		homes = []string{KindArchiveFolder(kind)}
	}
	homes = append(homes, home)
	slices.Sort(homes[1:])
	return s.publishArchiveHomesLocked(kind, homes)
}

func (s *Store) publishArchiveHomesLocked(kind string, homes []string) error {
	m := &s.months
	old := m.folders[kind]
	m.folders[kind] = homes
	if err := s.files.WriteJSON(archiveCalendar, m.folders); err != nil {
		if old == nil {
			delete(m.folders, kind)
		} else {
			m.folders[kind] = old
		}
		return err
	}
	return nil
}

// Only an explicit archive listing rediscovers month folders. A manual
// delete must retire the stale lookup and report the missing month. Don't
// hold up exact readers during ReadDir or overwrite a concurrent publication.
func (s *Store) listedArchiveHomes(kind string) ([]string, error) {
	old := s.archiveHomes(kind)
	disk, err := KindArchiveFolders(s.files.Root(), kind)
	if err != nil || slices.Equal(old, disk) {
		return disk, err
	}
	m := &s.months
	m.mu.Lock()
	current := m.folders[kind]
	if current != nil && !slices.Equal(current, old) {
		m.mu.Unlock()
		return current, nil
	}
	// A writer can recreate a missing folder that was already in the
	// calendar without changing the slice. Recheck removals under its lock.
	var gone []string
	for _, home := range old[1:] {
		if _, found := slices.BinarySearch(disk[1:], home); found {
			continue
		}
		present, checkErr := s.exists(home)
		if checkErr != nil || present {
			m.mu.Unlock()
			return old, checkErr
		}
		gone = append(gone, filepath.Base(home))
	}
	err = s.publishArchiveHomesLocked(kind, disk)
	m.mu.Unlock()
	if err != nil {
		return nil, err
	}
	if len(gone) > 0 {
		s.log.Info("jobs archive month folders gone, forgotten", "module", "jobs", "kind", kind, "months", gone, "cause", "the folders are no longer on disk")
	}
	return disk, nil
}
