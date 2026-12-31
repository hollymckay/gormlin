package jobfiles

import (
	"fmt"
	"os"
	"regexp"
	"sort"
	"strings"
	"sync"
)

// The jobs home keeps each kind in its own folder: jobs/<kind>/<id>.json with the job's sidecars beside it, and
// jobs/archive/<kind>/... once archived. A job's kind never changes, so the folder a job's files live in is fixed
// at its first write and only its placement (active or archived) moves. Listing one kind is one directory read;
// nothing else records which kind an id has (the filesystem is the index). An id names one job across every kind:
// a write that creates an id checks every kind's folders first (locate), so the same id is never created twice.
//
// A lookup by id alone (Read, ReadRetained, a sidecar, Archive, Delete) stats <id>.json in each kind's two folders
// until it finds the job: with the five kinds a data root holds today (command, child, dag, dag_command, goal) that
// is at most ten stats, a few tens of microseconds each, and a caller that knows the kind looks there first.

// validKind is a kind that can name a folder on every filesystem Gormlin runs on. Lower case only, so two kinds
// never share a folder on a case-insensitive filesystem; "archive" is the archive's own folder.
var validKind = regexp.MustCompile(`^[a-z0-9_-]{1,64}$`)

func checkKind(kind string) error {
	if !validKind.MatchString(kind) || kind == "archive" {
		return fmt.Errorf("job kind %q cannot name a jobs folder (lower-case letters, digits, '_' and '-'; not \"archive\")", kind)
	}
	return nil
}

// KindFolder is the folder that holds kind's active jobs: jobs/<kind>.
func KindFolder(kind string) string { return Folder + "/" + kind }

// KindArchiveFolder is kind's archive folder, jobs/archive/<kind>: its month folders (archive_months.go), and the
// jobs archived before months existed, flat, until offline preparation files them by month.
func KindArchiveFolder(kind string) string { return ArchiveFolder + "/" + kind }

// EnvelopePath is the data-root-relative path of an active job's file, jobs/<kind>/<id>.json (archived: the flat one).
func EnvelopePath(kind, id string, archived bool) string {
	return homeFor(kind, archived) + "/" + id + ".json"
}

// homeFor is kind's active folder, or its flat archive folder (the old layout's place for an archived job).
func homeFor(kind string, archived bool) string {
	if archived {
		return KindArchiveFolder(kind)
	}
	return KindFolder(kind)
}

// homeArchived reports whether home is one of the archive's kind folders.
func homeArchived(home string) bool { return strings.HasPrefix(home, ArchiveFolder+"/") }

// homeKind is the kind whose folder home is: jobs/<kind>, jobs/archive/<kind> or jobs/archive/<kind>/<YYYY-MM>.
func homeKind(home string) string {
	rest := strings.TrimPrefix(home, Folder+"/")
	if homeArchived(home) {
		rest = strings.TrimPrefix(home, ArchiveFolder+"/")
	}
	if slash := strings.IndexByte(rest, '/'); slash >= 0 {
		return rest[:slash]
	}
	return rest
}

// kindSet is the kinds that have a folder in either home, read from the two folder listings and grown by every
// write of a new kind. A listing of every kind re-reads it (two small directory reads: after the migration jobs/
// holds only the kind folders and archive/); a lookup by id uses it as it is and re-reads it only on a miss. It has its own mutex: placement lookups also run outside Store.mu (pinned writers).
type kindSet struct {
	mu     sync.Mutex
	names  []string
	loaded bool
}

// knownKinds returns the kinds with a folder. refresh re-reads the two listings (a lookup that found nothing).
func (s *Store) knownKinds(refresh bool) ([]string, error) {
	k := &s.kinds
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.loaded && !refresh {
		return k.names, nil
	}
	names, err := listKindFolders(s)
	if err != nil {
		return nil, err
	}
	k.names, k.loaded = names, true
	return names, nil
}

// noteKind adds kind to the set before its first file is written.
func (s *Store) noteKind(kind string) {
	k := &s.kinds
	k.mu.Lock()
	defer k.mu.Unlock()
	for _, name := range k.names {
		if name == kind {
			return
		}
	}
	names := append(append([]string(nil), k.names...), kind)
	sort.Strings(names)
	k.names = names
}

func listKindFolders(s *Store) ([]string, error) {
	seen := map[string]bool{}
	for _, folder := range []string{Folder, ArchiveFolder} {
		abs, err := s.files.Path(folder)
		if err != nil {
			return nil, err
		}
		entries, err := os.ReadDir(abs)
		if IsMissing(err) {
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("list %s: %w", folder, err)
		}
		for _, entry := range entries {
			if entry.IsDir() && checkKind(entry.Name()) == nil {
				seen[entry.Name()] = true
			}
		}
	}
	names := make([]string, 0, len(seen))
	for name := range seen {
		names = append(names, name)
	}
	sort.Strings(names)
	return names, nil
}

// uniqueInKind returns kind's folder that holds <id><ext>, "" when none does: the active folder, the flat archive
// folder or a month folder (kindHomes). It never chooses between two retained copies: both are preserved and an
// explicit repair is required.
func (s *Store) uniqueInKind(id, ext, kind string) (string, error) {
	found := ""
	for _, home := range s.kindHomes(kind) {
		ok, err := s.exists(home + "/" + id + ext)
		if err != nil {
			return "", err
		}
		if ok {
			if found != "" {
				return "", fmt.Errorf("job %s has conflicting %s copies in both homes; both preserved: %w", id, ext, errConflictingCopies)
			}
			found = home
		}
	}
	return found, nil
}

// uniqueLocked returns the folder, of any kind, that holds <id><ext> ("" when none). hint, when not empty, is the
// kind looked in first; a miss in every known kind re-reads the kind folders once (a kind created meanwhile).
func (s *Store) uniqueLocked(id, ext, hint string) (string, error) {
	if hint != "" {
		if home, err := s.uniqueInKind(id, ext, hint); err != nil || home != "" {
			return home, err
		}
	}
	checked := map[string]bool{hint: true}
	for _, refresh := range [2]bool{false, true} {
		kinds, err := s.knownKinds(refresh)
		if err != nil {
			return "", err
		}
		for _, kind := range kinds {
			if checked[kind] {
				continue
			}
			checked[kind] = true
			if home, err := s.uniqueInKind(id, ext, kind); err != nil || home != "" {
				return home, err
			}
		}
	}
	return "", nil
}
