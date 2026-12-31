package dag

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"time"

	"github.com/jeffpierce/gormlin/internal/gitworktree"
	"github.com/jeffpierce/gormlin/internal/seam"
)

const (
	cleanupDirtyCause   = "worktree_uncommitted_changes"
	cleanupIgnoredCause = "worktree_ignored_files_not_build_output"
	// cleanupHiddenCause: a tracked file has git's assume-unchanged or skip-worktree
	// bit, so git status cannot say whether it was edited.
	cleanupHiddenCause = "worktree_hidden_tracked_edits_possible"
	// cleanupNestedRepoCause: a repository or git directory lives inside ignored output.
	cleanupNestedRepoCause = "worktree_nested_repository_in_ignored_output"
)

// SweepTerminalWorktrees is one pass with the age policy off (tests and callers
// without settings); production runs SweepWorktrees (worktree_sweep.go).
func (s *Store) SweepTerminalWorktrees(ctx context.Context) error {
	return s.SweepWorktrees(ctx, 0, "startup")
}

// logLiveRunWorktrees says, once per run, that the checkouts of a run that is
// not terminal are left alone: a sweep keeps them and is silent about nothing.
func (s *Store) logLiveRunWorktrees(ctx context.Context, run *runDoc) {
	kept := 0
	for _, task := range run.Tasks {
		for _, attempt := range task.Attempts {
			if wt := attempt.Worktree; wt != nil && wt.State != "removed" && wt.State != "empty" {
				kept++
			}
		}
	}
	if kept > 0 {
		s.log.InfoContext(ctx, "DAG startup kept worktrees of a run that is not finished", "module", "dag", "run_id", run.RunID, "run_state", run.State, "worktrees", kept, "cause", "run_not_terminal")
	}
}

func (s *Store) cleanupTerminalRun(ctx context.Context, runID seam.OpaqueID) error {
	return s.cleanupTerminalRunWith(ctx, runID, newSweepState())
}

// sweepState is what one sweep remembers across runs: paths already warned
// about and unregistered residuals to summarize once.
type sweepState struct {
	warned    map[string]bool
	residuals map[string]bool
	// Compare the re-read run's current end with the same pass reference
	// instant. A resumed run can have ended again since candidate selection.
	ageAt           time.Time
	maxAge          time.Duration
	removalAttempts int
	history         *WorktreeSweepHistory
	selectWorktree  func(seam.OpaqueID, *worktreeDoc) bool
	tally           *sweepTally
}

func newSweepState() *sweepState {
	return &sweepState{warned: map[string]bool{}, residuals: map[string]bool{}, tally: newSweepTally(), history: new(WorktreeSweepHistory)}
}

func (st *sweepState) removalLimitHit() bool { return st.removalAttempts >= maxSweepRemovals }

func (st *sweepState) beginRemoval() bool {
	if st.removalLimitHit() {
		return false
	}
	st.removalAttempts++
	return true
}

func (st *sweepState) includesWorktree(attempt *attemptDoc) bool {
	return st.selectWorktree == nil || st.selectWorktree(attempt.ID, attempt.Worktree)
}

func (st *sweepState) isAged(run *runDoc) bool {
	if st.maxAge <= 0 {
		return false
	}
	ended, _ := runEndedAt(run)
	return !ended.IsZero() && st.ageAt.Sub(ended) >= st.maxAge
}

func (s *Store) cleanupTerminalRunWith(ctx context.Context, runID seam.OpaqueID, st *sweepState) error {
	run, err := s.copyRun(runID)
	if err != nil {
		return err
	}
	if !terminalRunForCleanup(run) {
		return nil
	}
	var cleanupErrors []error
	for _, task := range run.Tasks {
		for _, attempt := range task.Attempts {
			if st.removalLimitHit() {
				return errors.Join(cleanupErrors...)
			}
			if !st.includesWorktree(attempt) {
				continue
			}
			if wt := attempt.Worktree; wt != nil && wt.State == "retained_dirty" && !st.isAged(run) {
				cause := ""
				if wt.Cleanup != nil {
					cause = wt.Cleanup.Cause
				}
				s.log.InfoContext(ctx, "DAG startup kept worktree already retained for its work", "module", "dag", "run_id", run.RunID, "task_id", task.ID, "attempt_id", attempt.ID, "path", wt.Path, "cause", "already_retained", "retained_cause", cause)
				continue
			}
			_, _, _, ok, err := s.cleanupGate(ctx, run.RunID, task.ID, attempt.ID, st)
			if err != nil {
				cleanupErrors = append(cleanupErrors, fmt.Errorf("task %s attempt %s: %w", task.ID, attempt.ID, err))
				continue
			}
			if !ok {
				continue
			}
			if err := s.removeUnderFence(ctx, run.RunID, task.ID, attempt.ID, st); err != nil {
				cleanupErrors = append(cleanupErrors, fmt.Errorf("task %s attempt %s: %w", task.ID, attempt.ID, err))
			}
		}
	}
	return errors.Join(cleanupErrors...)
}

func terminalRunForCleanup(run *runDoc) bool {
	if run == nil || len(run.Tasks) == 0 || (run.State != "completed" && run.State != "failed" && run.State != "cancelled") {
		return false
	}
	for _, task := range run.Tasks {
		if !terminalTaskForCleanup(task) {
			return false
		}
	}
	return true
}

func terminalTaskForCleanup(task *taskDoc) bool {
	return task != nil && (task.State == "completed" || task.State == "failed" || task.State == "cancelled") && task.Pending == nil && task.QueuedRetry == nil && task.MergeConflict == nil
}
func validateCleanupTarget(dataRoot string, run *runDoc, wt *worktreeDoc) error {
	if run == nil || run.WorktreeBase == nil || wt == nil || wt.Path == "" || wt.Branch == "" {
		return errors.New("worktree_cleanup_identity_missing")
	}
	root, err := gitworktree.RootFor(dataRoot)
	if err != nil {
		return err
	}
	runDir := filepath.Join(root, string(run.RunID))
	path, err := filepath.Abs(wt.Path)
	if err != nil || filepath.Clean(filepath.Dir(path)) != filepath.Clean(runDir) {
		return errors.New("worktree_cleanup_path_outside_run")
	}
	if !strings.HasPrefix(wt.Branch, "gormlin/"+string(run.RunID)+"/") {
		return errors.New("worktree_cleanup_branch_outside_run")
	}
	return nil
}
