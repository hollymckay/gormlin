package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"time"

	"github.com/jeffpierce/gormlin/internal/conversation"
	"github.com/jeffpierce/gormlin/internal/dag"
	"github.com/jeffpierce/gormlin/internal/filestore"
	"github.com/jeffpierce/gormlin/internal/goals"
	"github.com/jeffpierce/gormlin/internal/jobfiles"
	"github.com/jeffpierce/gormlin/internal/jobs"
	"github.com/jeffpierce/gormlin/internal/review"
)

func recoveryFlagsOnly(fs *flag.FlagSet) bool {
	valid := fs.NArg() == 0
	fs.Visit(func(f *flag.Flag) {
		if f.Name != "prepare-job-recovery" && f.Name != "data-root" {
			valid = false
		}
	})
	return valid
}

// Called with the profile's exclusive headless writer claim. Do not compose
// any runtime owners, resume work, dispatch notifications or change histories.
func prepareJobRecovery(ctx context.Context, root string, log *slog.Logger, stdout, stderr io.Writer) int {
	started := time.Now()
	files, err := filestore.New(root, log)
	var inspected, outstanding int
	if err == nil {
		err = jobfiles.BeginRecoveryPreparation(files)
	}
	if err == nil {
		inspected, outstanding, err = prepareJobOwners(ctx, files, log, stdout)
	}
	if err != nil {
		fmt.Fprintf(stderr, "gormlin: job recovery preparation for %s failed after %d headers: %v\n", root, inspected, err)
		return exitFailure
	}
	fmt.Fprintf(stdout, "gormlin: prepared job recovery for %s: %d inspected, %d outstanding, %s\n", root, inspected, outstanding, time.Since(started))
	return exitOK
}

// The same rules apply when an operator restores one old archived job.
// These owners inspect only the named record and its own sidecars, never
// listing the jobs home or entering the live stores under the placement lock.
func recoveryClassifier(ctx context.Context, files *filestore.Store) func(jobfiles.Job) (bool, error) {
	return func(job jobfiles.Job) (bool, error) {
		switch job.Kind {
		case jobfiles.TrackedChildKind:
			return conversation.LegacyRecoveryPending(job)
		case jobfiles.TrackedDAGKind:
			if pending, err := dag.LegacyRecoveryPending(job); err != nil || pending {
				return pending, err
			}
			return dag.LegacyEvidencePending(files, job)
		case jobs.Kind:
			return jobs.LegacyRecoveryPending(job)
		case goals.KindGoal:
			return goals.PrepareJobRecovery(ctx, files, job)
		}
		return false, nil
	}
}

func prepareJobOwners(ctx context.Context, files *filestore.Store, log *slog.Logger, stdout io.Writer) (inspected, outstanding int, err error) {
	store, err := jobfiles.Open(files, log)
	if err != nil {
		return 0, 0, err
	}
	defer func() {
		if closeErr := store.Close(); err == nil {
			err = closeErr
		}
	}()
	// Older command results stay flat for the storage retention pass. All
	// other archive placement must finish before we index either home.
	report, err := store.MoveArchiveIntoMonths(ctx, jobs.Kind)
	if err != nil {
		return 0, 0, fmt.Errorf("file archived jobs by month: %w", err)
	}
	fmt.Fprintf(stdout, "gormlin: jobs archive filed by month: moved=%d already_monthly=%d failed=%d\n", report.Moved, report.AlreadyMonthly, report.Failed)
	for _, prepare := range []func(context.Context, *filestore.Store, *jobfiles.Store) error{
		conversation.PrepareChildHistory, jobs.PrepareRunIndex, review.PrepareRecovery,
	} {
		if err = prepare(ctx, files, store); err != nil {
			return 0, 0, err
		}
	}
	classify := recoveryClassifier(ctx, files)
	return store.PrepareRecovery(ctx, func(e jobfiles.RetainedEntry) (bool, error) {
		if e.Job.Kind == jobfiles.TrackedDAGKind {
			if err := dag.PrepareLegacyCheckouts(files, e.Job); err != nil {
				return false, err
			}
		}
		if !e.Archived {
			return classify(e.Job)
		}
		if e.Job.Kind == jobs.Kind {
			return jobs.LegacyArchivedRecoveryPending(e.Job)
		}
		return false, nil
	}, func() error { return dag.FinishLegacyCheckouts(files) })
}
