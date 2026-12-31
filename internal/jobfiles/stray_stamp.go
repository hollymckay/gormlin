package jobfiles

import (
	"context"
	"strings"
)

// stampExts are the two per-id files that only record when a job was placed: <id>.archived beside an archived
// envelope (archive_stamp.go) and <id>.restored beside a restored one (restore_stamp.go). Neither means anything
// once the job's envelope is gone: a person may delete an archived job's files by hand (ruling gormlin:198), and
// a stamp left behind must not make the storage sweep fail on it every pass.
var stampExts = []string{ArchiveStampExt, restoreStampExt}

// leftoverExts is every per-id file a job can leave behind when its envelope is gone: the sidecars and the two
// stamps. The leftover list (orphans.go) shows and deletes all of them.
var leftoverExts = append(append([]string(nil), Sidecars...), stampExts...)

// strayStamps counts what one listing pass removed, for its one summary line.
type strayStamps struct {
	removed int
	sample  []string // the first few paths, for the summary line
}

// dropStrayStamp removes rel, the stamp of id in kind's folder, when kind has no envelope of id in either home.
// The listing that found it held no lock, so the absence is checked again under the store lock: placement writes
// a stamp and moves the envelope beside it under that same lock, so a stamp seen without its envelope there is
// one whose job is gone. Each removal is a DEBUG line; the caller logs one INFO line for the pass (logStrays).
func (s *Store) dropStrayStamp(kind, id, rel string, strays *strayStamps) {
	if !validID.MatchString(id) {
		return
	}
	for _, home := range s.kindHomes(kind) {
		if ok, err := s.exists(home + "/" + id + ".json"); err == nil && ok {
			return // the job is there: the stamp is its own (a stat error is told again under the lock, below)
		}
	}
	removed, err := func() (bool, error) {
		defer s.lockFor("stray stamp removal")()
		home, err := s.uniqueInKind(id, ".json", kind)
		if err != nil || home != "" {
			return false, err
		}
		return true, s.files.Remove(rel)
	}()
	switch {
	case err != nil:
		s.log.Warn("job stamp of a deleted job was not removed", "module", "jobs", "job_id", id, "kind", kind, "path", rel,
			"cause", err.Error(), "effect", "the stamp is left in place and ignored; the next storage sweep tries again")
	case removed:
		s.log.Debug("job stamp removed, its job file is gone", "module", "jobs", "job_id", id, "kind", kind, "path", rel)
		strays.removed++
		if len(strays.sample) < 5 {
			strays.sample = append(strays.sample, rel)
		}
	}
}

// dropStrayRestoreStamps removes kind's <id>.restored stamps whose job is gone. A restore stamp is written into the
// active folder only while its envelope is restored beside it, so there are few of them.
func (s *Store) dropStrayRestoreStamps(ctx context.Context, kind string, strays *strayStamps) error {
	folder := KindFolder(kind)
	names, err := s.files.List(folder, restoreStampExt)
	if err != nil {
		return err
	}
	for _, name := range names {
		if err := ctx.Err(); err != nil {
			return err
		}
		s.dropStrayStamp(kind, strings.TrimSuffix(name, restoreStampExt), folder+"/"+name, strays)
	}
	return nil
}

// logStrays is the pass's one INFO line about stamps it removed; nothing is logged when there were none.
func (s *Store) logStrays(strays *strayStamps) {
	if strays.removed == 0 {
		return
	}
	s.log.Info("job stamps removed, their job files are gone", "module", "jobs", "removed", strays.removed, "sample", strays.sample,
		"cause", "no <id>.json in jobs/<kind>/ or jobs/archive/<kind>/[<YYYY-MM>/] (deleted by hand or from Admin)",
		"effect", "nothing reads them; the storage sweep no longer lists those jobs")
}
