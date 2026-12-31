package jobfiles

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

const (
	layoutPlanFile = "jobs-index/layout-migration.json"
	activeBulk     = ".jobs-bulk"
	archiveBulk    = Folder + "/.archive-bulk"
)

// A failed second rename could clear either kind or remove the entire plan
// while its first rename was still in effect. Check the old file if present,
// but never use it to decide which homes exist or where a file belongs.
func (s *Store) legacyLayoutPlan() (bool, error) {
	var plan struct {
		ActiveKind  string   `json:"active_kind"`
		ArchiveKind string   `json:"archive_kind"`
		Sort        []string `json:"sort"`
	}
	if err := s.files.ReadJSON(layoutPlanFile, &plan); IsMissing(err) {
		return false, s.requireAbsent(layoutPlanFile)
	} else if err != nil {
		return false, err
	}
	for _, kind := range []string{plan.ActiveKind, plan.ArchiveKind} {
		if kind != "" {
			if err := checkKind(kind); err != nil {
				return false, fmt.Errorf("%s: %w", layoutPlanFile, err)
			}
		}
	}
	for _, folder := range plan.Sort {
		kind := homeKind(folder)
		if checkKind(kind) != nil || folder != homeFor(kind, homeArchived(folder)) {
			return false, fmt.Errorf("%s: invalid sort folder %q", layoutPlanFile, folder)
		}
	}
	return true, nil
}

type layoutDir struct {
	folder, kind, month         string
	archived, staged, leftovers bool
}

// Walk only Jobs homes, never the contents of a command's .actions directory.
// The active rename could carry *both* archive/ and .archive-bulk, first
// inside .jobs-bulk and then inside jobs/<kind>. Each can contain a complete
// tree of kind/month folders, even alongside a repopulated jobs/archive.
func (d layoutDir) child(name string) (layoutDir, bool) {
	sub := d
	sub.folder += "/" + name
	switch {
	case d.leftovers:
		return layoutDir{}, false
	case sub.folder == leftoverFolder(d.archived):
		sub.leftovers = true
	case !d.archived && (name == "archive" || name == ".archive-bulk"):
		sub.archived, sub.kind = true, ""
		sub.staged = sub.folder != ArchiveFolder
	case d.kind == "" && checkKind(name) == nil:
		sub.kind = name
	case d.archived && d.kind != "" && d.month == "" && IsArchiveMonth(name):
		sub.month = name
	default:
		return layoutDir{}, false
	}
	return sub, true
}

type layoutInventory struct {
	files       []flatFile
	staged      []string // children before parents, for empty-directory removal only
	flat        int
	nonJobs     []string // regular files carried by a staged folder, never owner inputs
	nonJobBytes int64
}

func (s *Store) layoutFiles(inv *layoutInventory) error {
	for _, folder := range []string{Folder, activeBulk} {
		abs, err := s.files.Path(folder)
		if err != nil {
			return err
		}
		info, err := os.Lstat(abs)
		if IsMissing(err) {
			continue
		}
		if err != nil {
			return err
		}
		if !info.IsDir() {
			return fmt.Errorf("expected a jobs folder at %s", folder)
		}
		if err := s.inventoryDir(layoutDir{folder: folder, staged: folder == activeBulk}, inv); err != nil {
			return err
		}
	}
	return nil
}

func (s *Store) inventoryDir(d layoutDir, inv *layoutInventory) error {
	abs, err := s.files.Path(d.folder)
	if err != nil {
		return err
	}
	entries, err := os.ReadDir(abs)
	if err != nil {
		return fmt.Errorf("list %s: %w", d.folder, err)
	}
	for _, entry := range entries {
		name := entry.Name()
		if f, ok := flatEntry(d, entry); ok {
			if d.leftovers && f.ext == "" {
				return fmt.Errorf("unexpected envelope in leftover files: %s", flatRel(f))
			}
			info, err := entry.Info()
			if err != nil {
				return fmt.Errorf("inspect %s: %w", flatRel(f), err)
			}
			if !info.IsDir() {
				if !info.Mode().IsRegular() {
					return fmt.Errorf("expected a regular file at %s", flatRel(f))
				}
				f.size = info.Size()
			}
			inv.files = append(inv.files, f)
			if d.kind == "" && !d.staged && !d.leftovers {
				inv.flat++
			}
			continue
		}
		if strings.HasSuffix(strings.ToLower(name), ".json") {
			return fmt.Errorf("invalid job filename %s/%s", d.folder, name)
		}
		if sub, ok := d.child(name); ok && entry.IsDir() {
			if err := s.inventoryDir(sub, inv); err != nil {
				return err
			}
		} else if entry.Type()&os.ModeSymlink != 0 || name == ".archive-bulk" || name == "archive" {
			return fmt.Errorf("unexpected entry %s/%s in jobs layout; preserved for inspection", d.folder, name)
		} else if d.staged {
			// A whole-folder rename also carried interrupted writes such as
			// .<id>.archived.<random>.tmp. Never finish or discard those writes.
			rel := d.folder + "/" + name
			info, err := entry.Info()
			if err != nil {
				return fmt.Errorf("inspect %s: %w", rel, err)
			}
			if !info.Mode().IsRegular() {
				return fmt.Errorf("unexpected entry %s in jobs layout; preserved for inspection", rel)
			}
			inv.nonJobs = append(inv.nonJobs, rel)
			inv.nonJobBytes += info.Size()
		}
	}
	if d.staged {
		inv.staged = append(inv.staged, d.folder)
	}
	return nil
}

// Mirror each source path outside Jobs. A fresh private tree cannot reuse a
// previous pass's files or follow a link planted in its destination folders.
func (s *Store) preserveStagedNonJobs(inv *layoutInventory) error {
	if len(inv.nonJobs) == 0 {
		return nil
	}
	dir, err := os.MkdirTemp(s.files.Root(), "jobs-preserved-")
	if err != nil {
		return fmt.Errorf("create folder for non-job files: %w", err)
	}
	folder := filepath.Base(dir)
	for _, from := range inv.nonJobs {
		to := folder + "/" + from
		if err := s.migrateMove(from, to); err != nil {
			return fmt.Errorf("preserve %s at %s: %w", from, to, err)
		}
	}
	s.log.Info("jobs layout migration preserved non-job files", "module", "jobs", "receipt", true,
		"cause", "regular files carried by an interrupted folder move", "to", folder,
		"files", len(inv.nonJobs), "bytes", inv.nonJobBytes, "sample", inv.nonJobs[:min(len(inv.nonJobs), 5)])
	return nil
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
