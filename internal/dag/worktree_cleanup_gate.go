package dag

import (
	"context"
	"errors"
	"path/filepath"
	"strings"

	"github.com/jeffpierce/gormlin/internal/gitworktree"
	"github.com/jeffpierce/gormlin/internal/seam"
)

// cleanupGate re-reads the run and decides whether one attempt's checkout may
// be considered for removal. ok=false means keep it; every keep that is not a
// plain "nothing to do" is logged with its cause. It is called once before the
// command fence is taken and again under it, so the answer used for deletion is
// never older than the fence.
func (s *Store) cleanupGate(ctx context.Context, runID, taskID, attemptID seam.OpaqueID, st *sweepState) (*runDoc, *taskDoc, *attemptDoc, bool, error) {
	run, err := s.copyRun(runID)
	if err != nil {
		return nil, nil, nil, false, err
	}
	if !terminalRunForCleanup(run) {
		return nil, nil, nil, false, nil
	}
	task, attempt := run.attempt(attemptID)
	if task == nil || task.ID != taskID || attempt == nil || !terminalAttempt(attempt.State) || attempt.Worktree == nil || attempt.AdmissionPending != nil {
		return nil, nil, nil, false, nil
	}
	if !st.includesWorktree(attempt) {
		return nil, nil, nil, false, nil
	}
	wt := attempt.Worktree
	keep := func(message, cause string) (*runDoc, *taskDoc, *attemptDoc, bool, error) {
		s.log.InfoContext(ctx, message, "module", "dag", "run_id", run.RunID, "task_id", task.ID, "attempt_id", attempt.ID, "path", wt.Path, "cause", cause)
		return nil, nil, nil, false, nil
	}
	if activeHold(run, attempt.ID) {
		return keep("DAG startup kept worktree while task hold is active", "active_task_hold")
	}
	if !terminalTaskForCleanup(task) {
		return nil, nil, nil, false, nil
	}
	if !settledRun(run) {
		return keep("DAG startup kept worktree while the run still has unsettled attempts", "run_not_settled")
	}
	// "empty": the task-end offer already removed this checkout and recorded its
	// branch disposition.
	// A run past the age policy has its retained checkouts judged again: ignored
	// files no longer keep one, uncommitted work still does (worktree_sweep.go).
	aged := st.isAged(run)
	if wt.State == "removed" || wt.State == "empty" || (wt.State == "retained_dirty" && !aged) {
		return nil, nil, nil, false, nil
	}
	if s.worktreeCleanupReview == nil {
		return nil, nil, nil, false, errors.New("review_cleanup_gate_unavailable")
	}
	released, gateErr := s.worktreeCleanupReview.CanCleanupWorktree(ctx, run.RunID, task.ID, attempt.ID, "", run.Principal)
	if gateErr != nil {
		return nil, nil, nil, false, gateErr
	}
	if !released && !aged {
		return keep("DAG startup kept worktree for unreleased review proposal", "review_proposal_unreleased")
	}
	// Past the age policy an open review does not keep the checkout (Prime ruling
	// 2026-12-01: Prime lands by git merge, so open reviews never settle). The
	// branch stays; Review refuses landing it by name (review/checkout_removed.go).
	st.tally.openReview[attempt.ID] = !released
	cause, err := s.nestedRunHold(ctx, run, wt, st)
	if err != nil {
		return nil, nil, nil, false, err
	}
	if cause != "" {
		return keep("DAG startup kept worktree used by a nested run", cause)
	}
	return run, task, attempt, true, nil
}

// removeUnderFence takes the command-admission fence for exactly this checkout,
// re-checks every gate and the live command jobs under it, and only then lets
// the removal run. No command can start in the folder until it is released.
func (s *Store) removeUnderFence(ctx context.Context, runID, taskID, attemptID seam.OpaqueID, st *sweepState) error {
	fencer, ok := s.commandJobActivity.(seam.CommandJobWorkdirFence)
	if !ok {
		run, _, attempt, _, err := s.cleanupGate(ctx, runID, taskID, attemptID, st)
		if err != nil || run == nil {
			return err
		}
		s.log.InfoContext(ctx, "DAG startup kept worktree because command admission cannot be fenced", "module", "dag", "run_id", runID, "task_id", taskID, "attempt_id", attemptID, "path", attempt.Worktree.Path, "cause", "command_job_fence_unavailable")
		return nil
	}
	_, _, attempt, ok, err := s.cleanupGate(ctx, runID, taskID, attemptID, st)
	if err != nil || !ok {
		return err
	}
	snapshot, release, err := fencer.FenceCommandWorkdir(ctx, attempt.Worktree.Path)
	if err != nil {
		return err
	}
	defer release()
	if !snapshot.Available {
		return errors.New("command_job_activity_unavailable")
	}
	// Run creation is fenced the same way: from here no run can be created in this
	// checkout, and the nested-run check below reads live state (see nestedRunsIn).
	endRemoval, cause := s.beginCheckoutRemoval(attempt.Worktree.Path)
	if endRemoval == nil {
		s.log.InfoContext(ctx, "DAG startup kept worktree because a run is being created in it", "module", "dag", "run_id", runID, "task_id", taskID, "attempt_id", attemptID, "path", attempt.Worktree.Path, "cause", cause)
		return nil
	}
	defer endRemoval()
	run, task, attempt, ok, err := s.cleanupGate(ctx, runID, taskID, attemptID, st)
	if err != nil || !ok {
		return err
	}
	if commandJobUsesWorktree(snapshot.Jobs, attempt.Worktree.Path) {
		s.log.InfoContext(ctx, "DAG startup kept worktree used by active command job", "module", "dag", "run_id", run.RunID, "task_id", task.ID, "attempt_id", attempt.ID, "path", attempt.Worktree.Path, "cause", "active_command_job_uses_worktree")
		return nil
	}
	return s.cleanupAttemptWorktree(ctx, run, task, attempt, st)
}

func commandJobUsesWorktree(jobs []seam.CommandJobActivity, path string) bool {
	for _, job := range jobs {
		if job.WorkingDirectory != "" && gitworktree.PathWithin(path, job.WorkingDirectory) {
			return true
		}
	}
	return false
}

// nestedRunHold names why a checkout must stay because another run was started
// inside it: its workspace and recorded git base are this checkout, nested
// landing merges into it, and its commands run in it. A nested run that is not
// terminal, has an unreleased proposal, or still owns a checkout to settle
// keeps this one.
func (s *Store) nestedRunHold(ctx context.Context, run *runDoc, wt *worktreeDoc, st *sweepState) (string, error) {
	ids, err := s.nestedRunsIn(wt.Path)
	if err != nil {
		return "", err
	}
	for _, id := range ids {
		if id == run.RunID {
			continue
		}
		nested, err := s.copyRun(id)
		if err != nil {
			return "", err
		}
		if !terminalRunForCleanup(nested) {
			return "nested_run_not_terminal", nil
		}
		for _, t := range nested.Tasks {
			for _, a := range t.Attempts {
				if a.Worktree != nil && a.Worktree.State != "removed" && a.Worktree.State != "empty" && a.Worktree.State != "retained_dirty" {
					return "nested_run_checkout_not_settled", nil
				}
				released, err := s.worktreeCleanupReview.CanCleanupWorktree(ctx, nested.RunID, t.ID, a.ID, "", nested.Principal)
				if err != nil {
					return "", err
				}
				if !released && !st.isAged(run) {
					return "nested_run_proposal_unreleased", nil
				}
			}
		}
		// The nested run's artifacts are read from branch objects after this
		// checkout is gone, which only works through the repository's shared git
		// directory. A run recorded without it keeps the checkout.
		if cause := nestedRepositoryHold(ctx, s.log, nested, wt); cause != "" {
			return cause, nil
		}
	}
	return "", nil
}

// checkoutKey is the normalized <root>/<run>/<attempt> folder that contains p,
// or "" when p is not inside a worker checkout under root.
func checkoutKey(root, p string) string {
	if p == "" || !gitworktree.PathWithin(root, p) {
		return ""
	}
	absRoot, _ := filepath.Abs(root)
	absP, _ := filepath.Abs(p)
	rel, err := filepath.Rel(filepath.Clean(absRoot), filepath.Clean(absP))
	if err != nil {
		return ""
	}
	parts := strings.Split(rel, string(filepath.Separator))
	if len(parts) < 2 || parts[0] == "." || parts[1] == "" {
		return ""
	}
	return strings.ToLower(filepath.Join(absRoot, parts[0], parts[1]))
}
