package runartifacts

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sort"
	"time"

	"github.com/jeffpierce/gormlin/internal/objects"
	"github.com/jeffpierce/gormlin/internal/seam"
)

// PruneReport is what one prune pass did; the storage sweep logs it as its receipt.
type PruneReport struct {
	FilesConsidered int   // transcript copies found under run-artifacts/retained
	BytesConsidered int64 // their size
	FilesRemoved    int   // superseded copies deleted
	ObjectsRemoved  int   // their object-store twins deleted with them
	ViewsDeduped    int   // kept copies whose duplicate readable file was dropped (the object store keeps the bytes)
	BytesFreed      int64
	KeptNewest      int // the newest copy of each ended run's conversation
	KeptBusy        int // deferred until the object can be checked without racing publication
	KeptReferenced  int // copies of a run that has not ended, or that an export in this process names
	KeptRecent      int // too new to touch yet
	KeptUnreadable  int // not recognised as a transcript copy
	KeptUnknownRun  int // the run could not be read, so it was not judged finished
	Failed          int
	ElapsedMS       int64
}

// PruneTranscriptSnapshots removes the superseded transcript copies earlier versions of this package
// left behind: one copy of the whole growing transcript per refresh. For each run and conversation of
// a run that has ended it keeps the newest copy and deletes the rest, together with any
// unreferenced object-store twins. The conversation's own transcript file still holds everything, so these are
// derivative copies. It never touches a copy of a run that has not ended (running, paused, held), a
// copy an export in this process names, or one younger than minAge. A kept copy whose bytes are also
// in the object store (verified by digest) loses its readable duplicate; opening it makes the view
// again from the object (materializeObject). pause is the rest between deletions.
func (s *Store) PruneTranscriptSnapshots(ctx context.Context, minAge, pause time.Duration) (PruneReport, error) {
	began := time.Now()
	var report PruneReport
	defer func() { report.ElapsedMS = time.Since(began).Milliseconds() }()
	if s == nil || s.sources == nil || s.objects.Root == "" {
		return report, artifactError("prune_unavailable", "Run evidence is not connected.")
	}
	files, err := s.scanCopies(ctx, retainedRoot(s.objects.Root), &report)
	if err != nil {
		return report, err
	}
	s.loadEvidenceRecords() // so held names the recorded exports of earlier starts too
	held := s.mem.heldDigests()
	runState := map[seam.OpaqueID]string{} // per run: "ended", "live" or "unknown"
	groups := map[string][]*copyFile{}
	for _, f := range files {
		groups[f.key()] = append(groups[f.key()], f)
	}
	keep := map[string]bool{} // digests whose object must stay
	var remove, dedupe []*copyFile
	for _, group := range groups {
		run := group[0].run
		state, judged := runState[run]
		if !judged {
			ended, runErr := s.runEnded(ctx, run)
			switch {
			case runErr != nil:
				state = "unknown"
				s.log.Warn("storage prune: run not read, its transcript copies are kept", "module", "storage", "run_id", run, "cause", runErr.Error(), "effect", "kept; judged again next pass")
			case ended:
				state = "ended"
			default:
				state = "live"
			}
			runState[run] = state
		}
		if state != "ended" {
			if state == "unknown" {
				report.KeptUnknownRun += len(group)
			} else {
				report.KeptReferenced += len(group)
			}
			for _, f := range group {
				keep[f.digest] = true
			}
			continue
		}
		sort.Slice(group, func(i, j int) bool {
			a, b := group[i], group[j]
			if !a.modified.Equal(b.modified) {
				return a.modified.After(b.modified)
			}
			if a.generation != b.generation {
				return a.generation > b.generation
			}
			return a.path < b.path
		})
		report.KeptNewest++
		keep[group[0].digest] = true
		dedupe = append(dedupe, group[0])
		for _, f := range group[1:] {
			switch {
			case held[f.digest]:
				report.KeptReferenced++
				keep[f.digest] = true
			case time.Since(f.modified) < minAge:
				report.KeptRecent++
				keep[f.digest] = true
			default:
				remove = append(remove, f)
			}
		}
	}
	busy := make(map[string]bool)
	for _, f := range remove {
		if ctx.Err() != nil {
			return report, ctx.Err()
		}
		deferred, err := s.tryRemoveCopy(f, keep[f.digest], &report)
		if err != nil {
			return report, err
		}
		if deferred {
			busy[f.key()] = true
			continue
		}
		restFor(ctx, pause)
	}
	for _, f := range dedupe {
		if ctx.Err() != nil {
			return report, ctx.Err()
		}
		// The next scan needs the newer view to recognise a deferred copy as superseded.
		if !busy[f.key()] && time.Since(f.modified) >= minAge {
			s.dedupeView(ctx, f, &report)
			restFor(ctx, pause)
		}
	}
	return report, nil
}

// runEnded reports whether the run has ended. A run that no longer exists can never list or open its
// evidence again, so it counts as ended. Any other read failure is returned and the run is kept.
func (s *Store) runEnded(ctx context.Context, run seam.OpaqueID) (bool, error) {
	info, err := s.sources.ReadRun(ctx, run)
	if err == nil {
		return info.Finished(), nil
	}
	var typed seam.TypedError
	if errors.As(err, &typed) && typed.UnderlyingCause.Type == "run_missing" {
		return true, nil
	}
	return false, err
}

func (s *Store) tryRemoveCopy(f *copyFile, objectStays bool, report *PruneReport) (deferred bool, err error) {
	if objectStays {
		s.removeCopy(f, true, report)
		return false, nil
	}
	release := objects.TryHoldDeletion()
	if release == nil {
		report.KeptBusy++
		return true, nil
	}
	defer release()
	refs, err := s.artifactReferencedDigests()
	if err != nil {
		return false, err
	}
	s.removeCopy(f, refs[f.digest], report)
	return false, nil
}

// removeCopy deletes one superseded copy and, unless another reference shares the digest, its object.
func (s *Store) removeCopy(f *copyFile, objectStays bool, report *PruneReport) {
	_ = os.Chmod(f.path, 0o666) // the copy was written read-only
	if err := os.Remove(f.path); err != nil && !errors.Is(err, os.ErrNotExist) {
		report.Failed++
		s.log.Warn("storage prune: copy not removed", "module", "storage", "path", f.path, "digest", f.digest, "cause", err.Error(), "effect", "left as it is; tried again next pass")
		return
	}
	report.FilesRemoved++
	report.BytesFreed += f.size
	pruneEmptyDirs(f.path, f.digest)
	if objectStays {
		return
	}
	freed, err := s.objects.RemoveDigest(f.digest)
	if err != nil {
		report.Failed++
		s.log.Warn("storage prune: object not removed", "module", "storage", "digest", f.digest, "cause", err.Error(), "effect", "the object stays; tried again next pass")
		return
	}
	if freed > 0 {
		report.ObjectsRemoved++
		report.BytesFreed += freed
	}
}

// dedupeView drops a kept copy's readable file when the object store verifiably holds the same bytes,
// so one store keeps the copy instead of two.
func (s *Store) dedupeView(ctx context.Context, f *copyFile, report *PruneReport) {
	if _, err := s.objects.Read(ctx, objects.Ref{Digest: f.digest, MediaType: "application/json", Size: f.size}); err != nil {
		if ctx.Err() == nil && !isMissingObject(err) {
			report.Failed++
			s.log.Warn("storage prune: object not verified, readable copy kept", "module", "storage", "path", f.path, "digest", f.digest, "cause", err.Error(), "effect", "kept")
		}
		return // no verified object: this file is the only copy
	}
	_ = os.Chmod(f.path, 0o666)
	if err := os.Remove(f.path); err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			report.Failed++
			s.log.Warn("storage prune: duplicate readable copy not removed", "module", "storage", "path", f.path, "digest", f.digest, "cause", err.Error(), "effect", "left as it is; tried again next pass")
		}
		return
	}
	pruneEmptyDirs(f.path, f.digest)
	report.ViewsDeduped++
	report.BytesFreed += f.size
}

func isMissingObject(err error) bool {
	var objectErr *objects.Error
	return errors.As(err, &objectErr) && objectErr.Code == objects.CodeMissing
}

func restFor(ctx context.Context, pause time.Duration) {
	if pause <= 0 {
		return
	}
	select {
	case <-ctx.Done():
	case <-time.After(pause):
	}
}

// pruneEmptyDirs removes the folders a deleted copy leaves empty, up to and including its digest
// folder; os.Remove refuses a folder that still holds something.
func pruneEmptyDirs(path, digest string) {
	for dir := filepath.Dir(path); filepath.Base(dir) != "retained"; dir = filepath.Dir(dir) {
		if os.Remove(dir) != nil || filepath.Base(dir) == digest {
			return
		}
	}
}
