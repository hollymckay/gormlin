package jobfiles

import (
	"context"
	"os"
	"strings"
	"time"
)

// ArchivePlacement describes where a job is filed and when it was archived.
// ArchivedAt is zero for legacy jobs without a readable placement stamp.
type ArchivePlacement struct {
	Month      string
	ArchivedAt time.Time
}

// ReadArchived reads an archived envelope and its placement, without the jobs-home mutex (read_offlock.go): the
// envelope and its stamp are each read whole through handles that share delete. A restore or re-archive between the
// two reads is seen as the placement the envelope was read from, as a reader that let go of the mutex before using
// its answer always saw.
func (s *Store) ReadArchived(ctx context.Context, id string) (Job, ArchivePlacement, error) {
	finish, err := s.beginUse()
	if err != nil {
		return Job{}, ArchivePlacement{}, err
	}
	defer finish()
	if err := ctx.Err(); err != nil {
		return Job{}, ArchivePlacement{}, err
	}
	job, folder, err := s.readPlacedEnvelope(id, func() (string, error) { return s.jobFolderLocked(id, s.kindHint(id)) })
	if err != nil {
		return Job{}, ArchivePlacement{}, err
	}
	if !homeArchived(folder) {
		return Job{}, ArchivePlacement{}, ErrNotArchived
	}
	return job, s.archivePlacementLocked(job, folder), nil
}

func (s *Store) archivePlacementLocked(job Job, folder string) ArchivePlacement {
	at := s.archiveDisplayTimeLocked(job, folder)
	return ArchivePlacement{Month: s.archiveMonthLocked(job, folder, at), ArchivedAt: at}
}

// archiveMonthLocked takes the folder as the authority once the envelope is monthly.
// For a flat envelope, a timestamp is needed only when the activity time is absent.
func (s *Store) archiveMonthLocked(job Job, folder string, at time.Time) string {
	if _, month, found := strings.Cut(strings.TrimPrefix(folder, ArchiveFolder+"/"), "/"); found && IsArchiveMonth(month) {
		return month
	}
	if !job.UpdatedAt.IsZero() {
		return MonthOf(job.UpdatedAt)
	}
	if at.IsZero() {
		// A flat archive with no stamp has no recorded archive time. Use the
		// envelope mtime for grouping only, without making it eligible for age deletion.
		if path, err := s.files.Path(folder + "/" + job.ID + ".json"); err == nil {
			if info, err := os.Stat(path); err == nil {
				at = info.ModTime()
			}
		}
	}
	return JobArchiveMonth(job, at)
}

func (s *Store) archiveDisplayTimeLocked(job Job, folder string) time.Time {
	at, err := s.archivedAtLocked(folder, job.ID)
	if err != nil && folder == KindArchiveFolder(job.Kind) {
		// An interrupted move may have placed the stamp before the envelope.
		for _, other := range s.archiveHomes(job.Kind)[1:] {
			if at, err = s.archivedAtLocked(other, job.ID); err == nil {
				break
			}
		}
	}
	return at
}
