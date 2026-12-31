package jobfiles

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"
)

// Legacy Jobs filing runs only under the offline profile claim. Move the
// sidecars and stamp first, the envelope last. If preparation is interrupted,
// a repeated pass resumes from the flat envelope without replacing files.

// ArchiveMonthReport is what one MoveArchiveIntoMonths did.
type ArchiveMonthReport struct {
	Listed, Moved, AlreadyMonthly, Busy, Gone, Failed int
	Months                                            map[string]int // month -> jobs moved into it
	Skipped                                           []string       // kinds left flat
	FailedSample                                      []string       // the first few failures, "id: cause"
}

// MoveArchiveIntoMonths files legacy archives before recovery classification.
// Busy, missing and failed placements are errors under the exclusive claim.
func (s *Store) MoveArchiveIntoMonths(ctx context.Context, skip string) (report ArchiveMonthReport, result error) {
	report.Months = map[string]int{}
	started := time.Now()
	defer func() { s.logArchiveMonths(report, started, result) }()
	finish, err := s.beginUse()
	if err != nil {
		return report, err
	}
	defer finish()
	if !s.preparing {
		return report, fmt.Errorf("archive filing requires the offline store")
	}
	kinds, err := s.knownKinds(true)
	if err != nil {
		return report, err
	}
	for _, kind := range kinds {
		if err := ctx.Err(); err != nil {
			return report, err
		}
		if kind == skip {
			report.Skipped = append(report.Skipped, kind)
			continue
		}
		for _, home := range s.archiveHomes(kind)[1:] {
			if err := ctx.Err(); err != nil {
				return report, err
			}
			names, err := s.files.List(home, ".json")
			if err != nil {
				return report, err
			}
			report.AlreadyMonthly += len(names)
		}
		flat := KindArchiveFolder(kind)
		names, err := s.files.List(flat, ".json")
		if err != nil {
			return report, err
		}
		for _, name := range names {
			if err := ctx.Err(); err != nil {
				return report, err
			}
			report.Listed++
			s.moveIntoMonth(kind, strings.TrimSuffix(name, ".json"), &report)
			if report.Failed+report.Busy+report.Gone != 0 || report.Moved != report.Listed {
				return report, fmt.Errorf("archive placement incomplete for %s/%s: busy=%d gone=%d failed=%d %v", kind, name, report.Busy, report.Gone, report.Failed, report.FailedSample)
			}
		}
	}
	return report, nil
}

// moveIntoMonth files one flat archived job, counting what happened in report.
func (s *Store) moveIntoMonth(kind, id string, report *ArchiveMonthReport) {
	if !validID.MatchString(id) {
		s.archiveMoveFailed(report, id, fmt.Errorf("invalid job ID"))
		return
	}
	lease, err := s.tryBeginPlacement(id)
	if errors.Is(err, ErrFinalizationBusy) {
		report.Busy++
		s.log.Debug("jobs archive month move: job busy, left for offline preparation", "module", "jobs", "job_id", id, "kind", kind)
		return
	}
	if err != nil {
		s.archiveMoveFailed(report, id, err)
		return
	}
	defer lease.Release()
	month, err := func() (string, error) {
		defer s.lockFor("archive month move")()
		return s.moveIntoMonthLocked(kind, id)
	}()
	switch {
	case IsMissing(err):
		report.Gone++ // restored, deleted or moved meanwhile, by a person or by hand
	case err != nil:
		s.archiveMoveFailed(report, id, err)
	case month != "":
		report.Moved++
		report.Months[month]++
		s.log.Debug("jobs archive month move: job filed", "module", "jobs", "job_id", id, "kind", kind, "month", month)
	}
}

// moveIntoMonthLocked moves id's files from the flat archive folder into its month folder. The caller holds mu and
// id's placement lease. It returns the month, or "" when the job is no longer flat.
func (s *Store) moveIntoMonthLocked(kind, id string) (string, error) {
	// The renames below move the envelope between the flat and month archive folders; this defer runs before the
	// caller releases mu, so the "still" it publishes is the last word on the move (placement_generation.go).
	s.beginPlacementMove(id)
	defer s.endPlacementMove(id)
	flat := KindArchiveFolder(kind)
	job, folder, err := s.readRetainedLocked(id, kind)
	if err != nil {
		return "", err
	}
	if folder != flat {
		return "", nil
	}
	if job.Kind != kind {
		return "", fmt.Errorf("envelope kind %q differs from folder kind %q", job.Kind, kind)
	}
	month := s.archivePlacementLocked(job, flat).Month
	to := KindArchiveMonthFolder(kind, month)
	if err := s.prepareArchiveMonth(kind, month); err != nil {
		return "", err
	}
	s.noteSidecarsLocked(id)
	s.noteRetainedChangeLocked(id, kind)
	for _, ext := range append(append([]string(nil), Sidecars...), ArchiveStampExt, ".json") { // the envelope last
		if err := s.moveNoReplace(flat+"/"+id+ext, to+"/"+id+ext); err != nil {
			return "", fmt.Errorf("move %s%s into %s (what moved stays there and is read there; repeat offline preparation to finish): %w", id, ext, to, err)
		}
	}
	return month, nil
}

// moveNoReplace renames from to to unless to exists; a missing from is nothing to move.
func (s *Store) moveNoReplace(from, to string) error {
	if ok, err := s.exists(from); err != nil || !ok {
		return err
	}
	if ok, err := s.exists(to); err != nil {
		return err
	} else if ok {
		return errTargetExists(to)
	}
	return s.files.Move(from, to)
}

func (s *Store) archiveMoveFailed(report *ArchiveMonthReport, id string, err error) {
	report.Failed++
	if len(report.FailedSample) < 5 {
		report.FailedSample = append(report.FailedSample, id+": "+err.Error())
	}
	s.log.Debug("jobs archive month move: job left flat", "module", "jobs", "job_id", id, "cause", err.Error())
}

// logArchiveMonths is the pass's INFO receipt, including passes with no flat files to move.
func (s *Store) logArchiveMonths(r ArchiveMonthReport, started time.Time, stopped error) {
	months := make([]string, 0, len(r.Months))
	for month, n := range r.Months {
		months = append(months, fmt.Sprintf("%s=%d", month, n))
	}
	sort.Strings(months)
	args := []any{"module", "jobs", "listed", r.Listed, "moved", r.Moved, "already_monthly", r.AlreadyMonthly, "months", months, "busy", r.Busy, "gone", r.Gone,
		"failed", r.Failed, "failed_sample", r.FailedSample, "skipped_kinds", r.Skipped, "elapsed_ms", time.Since(started).Milliseconds()}
	if stopped != nil {
		args = append(args, "stopped", stopped.Error(), "effect", "repeat offline preparation to finish")
	}
	s.log.Info("jobs archive filed by month", args...)
}
