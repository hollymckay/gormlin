package jobfiles

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/jeffpierce/gormlin/internal/seam"
)

// ArchiveStamp is an in-process snapshot boundary. A restart changes Epoch.
type ArchiveStamp struct {
	Epoch    string
	Revision uint64
}

var ErrArchiveChanged = errors.New("archive changed during discovery; refresh the list")

func (s *Store) ArchiveStamp() ArchiveStamp {
	finish, err := s.beginUse()
	if err != nil {
		return ArchiveStamp{}
	}
	defer finish()
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.archiveEpoch == "" {
		s.archiveEpoch = string(seam.NewOpaqueID())
	}
	return ArchiveStamp{Epoch: s.archiveEpoch, Revision: s.archiveRevision}
}

// ScanArchived streams retained envelopes without holding the placement lock
// across visit. An unreadable or ambiguous item is reported to visit, never
// silently skipped. The stamp is a cache key for callers that keep what they
// derived; a change while scanning is not an error, the scan reports what it visited.
func (s *Store) ScanArchived(ctx context.Context, visit func(Job, string, error) error) (ArchiveStamp, error) {
	finish, err := s.beginUse()
	if err != nil {
		return ArchiveStamp{}, err
	}
	defer finish()
	start := s.ArchiveStamp()
	if err := ctx.Err(); err != nil {
		return start, err
	}
	kinds, err := s.knownKinds(true)
	if err != nil {
		return start, err
	}
	for _, kind := range kinds {
		if err := s.scanArchivedKind(ctx, kind, visit); err != nil {
			return start, err
		}
	}
	return start, nil
}

// scanArchivedKind streams one kind's archive folders: the flat one and each month folder.
func (s *Store) scanArchivedKind(ctx context.Context, kind string, visit func(Job, string, error) error) error {
	seen := make(map[string]bool)
	homes, err := s.listedArchiveHomes(kind)
	if err != nil {
		return err
	}
	for _, folder := range homes {
		if err := s.scanArchivedFolder(ctx, kind, folder, seen, visit); err != nil {
			return err
		}
	}
	return nil
}

// scanArchivedFolder streams one archive folder of kind. A folder that is gone (deleted by hand) holds nothing.
func (s *Store) scanArchivedFolder(ctx context.Context, kind, folder string, seen map[string]bool, visit func(Job, string, error) error) error {
	path, err := s.files.Path(folder)
	if err != nil {
		return err
	}
	dir, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer dir.Close()
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		entries, readErr := dir.ReadDir(64)
		for _, entry := range entries {
			if err := ctx.Err(); err != nil {
				return err
			}
			name := entry.Name()
			if !strings.HasSuffix(name, ".json") || strings.HasPrefix(name, ".") {
				continue
			}
			id := strings.TrimSuffix(name, ".json")
			var job Job
			var month string
			var itemErr error
			if entry.IsDir() || !validID.MatchString(id) {
				itemErr = fmt.Errorf("archived envelope has an invalid file identity")
			} else {
				if seen[id] {
					continue // a flat envelope already read may now also be listed in its month
				}
				job, month, itemErr = s.readArchiveMonthHinted(id, kind)
				if IsMissing(itemErr) || errors.Is(itemErr, ErrNotArchived) {
					s.log.Info("archived job left out of discovery", "module", "jobs", "kind", kind, "job_id", id, "folder", folder, "cause", itemErr)
					continue
				}
				seen[id] = true
			}
			// Replay facts are internal retained evidence, not archive rows.
			// The strict replay inventory uses ScanRetained and still sees them.
			if itemErr == nil && job.Kind == DAGReplayKind {
				if _, replayErr := validateDAGReplayRecord(job); replayErr != nil {
					itemErr = replayErr
				} else {
					continue
				}
			}
			if err := visit(job, month, itemErr); err != nil {
				return err
			}
		}
		if readErr != nil {
			if errors.Is(readErr, io.EOF) || IsMissing(readErr) {
				break
			}
			return readErr
		}
	}
	return nil
}

func (s *Store) readArchiveMonthHinted(id, kind string) (Job, string, error) {
	defer s.lockFor("archive month read")()
	job, folder, err := s.readRetainedLocked(id, kind)
	if err != nil {
		return Job{}, "", err
	}
	if !homeArchived(folder) {
		return Job{}, "", ErrNotArchived
	}
	var fallback time.Time
	if job.UpdatedAt.IsZero() && folder == KindArchiveFolder(kind) {
		fallback = s.archiveDisplayTimeLocked(job, folder)
	}
	return job, s.archiveMonthLocked(job, folder, fallback), nil
}
