package dag

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"sort"
	"time"

	"github.com/jeffpierce/gormlin/internal/gitworktree"
	"github.com/jeffpierce/gormlin/internal/jobfiles"
	"github.com/jeffpierce/gormlin/internal/seam"
)

// maxListedPaths bounds the kept_dirty list in the receipt; the count is always exact.
const maxListedPaths = 50

// maxSweepRemovals bounds checkout removal attempts, not inspected runs or inner retries.
const maxSweepRemovals = 64

// sweepTally is what one worktree pass did, for its one receipt.
type sweepTally struct {
	removed, removedOpenReview, keptRecent, skippedUnsettled, stuck int
	bytesFreed                                                      int64
	keptDirty                                                       []string
	kept                                                            map[string]int // other keep causes
	openReview                                                      map[seam.OpaqueID]bool
	repos, runDirs                                                  map[string]bool // where a checkout was removed: prune once, drop the empty run folder
}

// accounted is how many kept checkouts the tally already names a cause for.
func (t *sweepTally) accounted() int {
	n := len(t.keptDirty) + t.stuck
	for _, c := range t.kept {
		n += c
	}
	return n
}

func newSweepTally() *sweepTally {
	return &sweepTally{kept: map[string]int{}, openReview: map[seam.OpaqueID]bool{}, repos: map[string]bool{}, runDirs: map[string]bool{}}
}

// SweepWorktrees is the one worktree cleanup pass, at startup after review load
// and every few hours (cmd/gormlin/worktree_sweep.go). It removes the clean
// checkouts of DAG runs that ended (completed, failed, or stopped and fully
// settled), keeping every branch. maxAge > 0 is the age policy: a run that
// ended at least maxAge ago loses its clean checkouts even with an open review
// changeset or ignored files (node_modules, build output); a younger one keeps
// the older rules (only released reviews, only known build output). A run that
// is running, held, stopping or not settled is never touched. One INFO receipt.
func (s *Store) SweepWorktrees(ctx context.Context, maxAge time.Duration, trigger string) error {
	return new(WorktreeSweepHistory).Sweep(ctx, s, maxAge, trigger)
}

// WorktreeSweepHistory belongs to one sequential sweep scheduler. A failed
// prune remains pending for its next pass, even if that pass removes nothing.
type WorktreeSweepHistory struct {
	failedPrunes map[string]pruneFailure
}

type pruneFailure struct {
	first  time.Time
	count  int
	warned bool
}

func (h *WorktreeSweepHistory) Sweep(ctx context.Context, s *Store, maxAge time.Duration, trigger string) error {
	started := time.Now()
	jobs, err := s.jobs()
	if err != nil {
		return err
	}
	rows, err := jobs.ListRecoveryEnvelopes(kindDAG)
	if err != nil {
		return err
	}
	st := newSweepState()
	st.ageAt, st.maxAge, st.history = started, maxAge, h
	deferred, seen, processed := 0, 0, 0
	type sweepCandidate struct {
		run                        *runDoc
		ended                      time.Time
		pending                    map[seam.OpaqueID]bool
		fresh                      bool
		started, offered, deferred bool
	}
	var candidates []sweepCandidate
	for _, env := range rows {
		if settledInterruption(env) {
			continue
		}
		seen++
		if err := ctx.Err(); err != nil {
			return err
		}
		job, err := jobs.ReadActiveExact(env.ID)
		if jobfiles.IsMissing(err) {
			continue
		}
		if err != nil {
			return fmt.Errorf("dag: worktree sweep could not open run %s: %w", env.ID, err)
		}
		if job.Kind != kindDAG {
			continue
		}
		run, err := decodeRun(job)
		if err != nil {
			return fmt.Errorf("dag: worktree sweep could not read run %s: %w", job.ID, err)
		}
		if !terminalRunForCleanup(run) || !settledRun(run) {
			st.tally.skippedUnsettled += liveWorktrees(run)
			s.logLiveRunWorktrees(ctx, run)
			continue
		}
		if liveWorktrees(run) == 0 {
			continue
		}
		ended, source := runEndedAt(run)
		if maxAge > 0 && !ended.IsZero() && started.Sub(ended) >= maxAge {
			s.log.DebugContext(ctx, "DAG worktree sweep: run past the age policy", "module", "dag", "run_id", run.RunID, "run_state", run.State, "ended_at", ended, "ended_at_source", source)
		}
		candidate := sweepCandidate{run: run, ended: ended}
		for _, task := range run.Tasks {
			for _, attempt := range task.Attempts {
				if wt := attempt.Worktree; wt != nil && wt.State != "removed" && wt.State != "empty" {
					if wt.State == "cleanup_pending" {
						if candidate.pending == nil {
							candidate.pending = make(map[seam.OpaqueID]bool)
						}
						candidate.pending[attempt.ID] = true
					} else {
						candidate.fresh = true
					}
				}
			}
		}
		candidates = append(candidates, candidate)
	}
	// Oldest-ended first. A nested checkout still protects its parent via the
	// ordinary cleanup gate; the parent can be reconsidered on the next pass.
	sort.SliceStable(candidates, func(i, j int) bool {
		a, b := candidates[i], candidates[j]
		if !a.ended.Equal(b.ended) {
			return !a.ended.IsZero() && (b.ended.IsZero() || a.ended.Before(b.ended))
		}
		return a.run.RunID < b.run.RunID
	})
	// A pass always considers never-stuck checkouts before retrying a pending
	// one, including mixed-state runs. Keep oldest-ended ordering in each group.
	// Snapshot pending IDs so a new failure cannot be retried again in this pass.
	for _, pending := range []bool{false, true} {
		for i := range candidates {
			if st.removalLimitHit() {
				break
			}
			candidate := &candidates[i]
			if (!pending && !candidate.fresh) || (pending && len(candidate.pending) == 0) {
				continue
			}
			if err := ctx.Err(); err != nil {
				return err
			}
			run := candidate.run
			if !candidate.started {
				candidate.started = true
				processed++
				// Finish any offer left active by a crash before deleting its source.
				if err := s.offerFinishedWorktrees(ctx, run.RunID); err != nil {
					deferred++
					s.log.InfoContext(ctx, "DAG startup worktree offer deferred", "module", "dag", "run_id", run.RunID, "cause", err.Error())
					continue
				}
				candidate.offered = true
			}
			if !candidate.offered {
				continue
			}
			st.selectWorktree = func(id seam.OpaqueID, wt *worktreeDoc) bool {
				return wt != nil && candidate.pending[id] == pending && (wt.State == "cleanup_pending") == pending
			}
			accounted := st.tally.accounted()
			if err := s.cleanupTerminalRunWith(ctx, run.RunID, st); err != nil {
				if !candidate.deferred {
					candidate.deferred = true
					deferred++
				}
				s.log.InfoContext(ctx, "DAG startup worktree cleanup deferred", "module", "dag", "run_id", run.RunID, "cause", err.Error())
			}
			if after, err := s.copyRun(run.RunID); err == nil {
				left := countLiveWorktrees(after, func(id seam.OpaqueID) bool { return candidate.pending[id] == pending })
				if !st.isAged(after) {
					st.tally.keptRecent += left
				} else if other := left - (st.tally.accounted() - accounted); other > 0 {
					st.tally.kept["gate_see_log"] += other
				}
			}
		}
	}
	st.selectWorktree = nil
	s.finishSweep(ctx, st, time.Now)
	if len(st.residuals) > 0 {
		paths := make([]string, 0, len(st.residuals))
		for path := range st.residuals {
			paths = append(paths, path)
		}
		sort.Strings(paths)
		s.log.InfoContext(ctx, "DAG startup found unregistered worktree residuals", "module", "dag", "count", len(paths), "paths", paths, "cause", "not_removed_without_exact_git_registration")
	}
	t := st.tally
	listed := t.keptDirty
	if len(listed) > maxListedPaths {
		listed = listed[:maxListedPaths]
	}
	s.log.InfoContext(ctx, "DAG worktree sweep complete", "module", "dag", "receipt", true, "trigger", trigger, "source", "recovery_envelopes",
		"delete_after_hours", maxAge.Hours(), "runs_seen", seen, "candidates_processed", processed, "candidates_remaining", len(candidates)-processed,
		"candidate_limit", maxSweepRemovals, "removal_attempts", st.removalAttempts, "candidate_limit_hit", st.removalLimitHit(), "removed", t.removed, "removed_open_review", t.removedOpenReview,
		"bytes_freed", t.bytesFreed, "kept_dirty_count", len(t.keptDirty), "kept_dirty", listed, "kept_recent", t.keptRecent,
		"skipped_unsettled", t.skippedUnsettled, "kept_other", keptText(t.kept), "stuck", t.stuck,
		"runs_with_deferred_cleanup", deferred, "elapsed_ms", time.Since(started).Milliseconds())
	return nil
}

// finishSweep prunes git's worktree records once per repository that lost a
// checkout this pass, and removes each run folder left empty (os.Remove never
// deletes a folder that still holds anything).
func (s *Store) finishSweep(ctx context.Context, st *sweepState, clock func() time.Time) {
	if st.history.failedPrunes == nil {
		st.history.failedPrunes = make(map[string]pruneFailure)
	}
	repos := make(map[string]bool, len(st.tally.repos)+len(st.history.failedPrunes))
	for repo := range st.tally.repos {
		repos[repo] = true
	}
	for repo := range st.history.failedPrunes {
		repos[repo] = true
	}
	for repo := range repos {
		previous := st.history.failedPrunes[repo]
		err := gitworktree.Prune(ctx, s.log, repo)
		if err == nil {
			delete(st.history.failedPrunes, repo)
			if previous.count != 0 {
				s.log.InfoContext(ctx, "DAG worktree sweep: git worktree prune recovered", "module", "dag", "repo", repo, "failures", previous.count)
			}
			continue
		}
		if ctx.Err() != nil {
			s.log.InfoContext(ctx, "DAG worktree sweep: git worktree prune interrupted", "module", "dag", "repo", repo, "cause", err.Error())
			continue
		}
		at := clock()
		if previous.count == 0 {
			previous.first = at
		}
		previous.count++
		level := slog.LevelInfo
		if !previous.warned && (previous.count >= 3 || at.Sub(previous.first) >= 30*time.Second) {
			level = slog.LevelWarn
			previous.warned = true
		}
		st.history.failedPrunes[repo] = previous
		s.log.Log(ctx, level, "DAG worktree sweep: git worktree prune failed", "module", "dag", "repo", repo,
			"cause", err.Error(), "failures", previous.count, "effect", "stale worktree records stay until the next pass")
	}
	for dir := range st.tally.runDirs {
		if err := os.Remove(dir); err == nil {
			s.log.DebugContext(ctx, "DAG worktree sweep: empty run folder removed", "module", "dag", "path", dir)
		} else if !os.IsNotExist(err) {
			s.log.DebugContext(ctx, "DAG worktree sweep: run folder kept", "module", "dag", "path", dir, "cause", err.Error())
		}
	}
}
