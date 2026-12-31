package dag

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"

	"github.com/jeffpierce/gormlin/internal/gitworktree"
	"github.com/jeffpierce/gormlin/internal/seam"
)

var unsafeName = regexp.MustCompile(`[^A-Za-z0-9._-]`)

// provisionWorktree gives one new attempt its own worktree and branch, before
// the worker's child exists. A root starts at the run's base commit; a
// dependent starts at its predecessors' code (worktreeStart). It returns nil when the
// run has no git workspace to isolate (decided once per run and receipted).
// The worktree lives in the data root's sibling worktree folder
// (gitworktree.RootFor), named for run and task: outside the data root the
// sandbox protects, and never inside the user's checkout.
func (s *Store) provisionWorktree(ctx context.Context, run *runDoc, task *taskDoc, ordinal int, actions ...*preparedAdmissionAction) (*worktreeDoc, error) {
	queued := queuedExecutionFrom(ctx)
	if queued != nil {
		if err := s.admissionRead(ctx, run.RunID, func(r *runDoc) error {
			return s.qualifyQueuedReservation(r, queued)
		}); err != nil {
			return nil, err
		}
	}
	if run.Workspace == nil || run.Workspace.Selection.Path == "" {
		s.admissionLogger(ctx).Info("DAG worktree isolation skipped", "module", "dag", "run_id", run.RunID, "task_id", task.ID, "cause", "run_has_no_workspace_path")
		return nil, nil
	}
	if run.Isolation == "" {
		base, found, err := gitworktree.Inspect(ctx, s.admissionLogger(ctx), run.Workspace.Selection.Path)
		if err != nil {
			var failure seam.TypedError
			if errors.As(err, &failure) {
				s.admissionLogger(ctx).Warn("DAG worktree discovery failed", "module", "dag", "run_id", run.RunID, "task_id", task.ID,
					"cause", failure.UnderlyingCause.Type, "detail", failure.UnderlyingCause.Message,
					"effect", "worker not started; discovery will be retried")
			}
			return nil, err
		}
		mode := "none"
		if found {
			if err := s.registerCheckoutUse(run.RunID, base.Repo, base.CommonDir); err != nil {
				return nil, err
			}
			mode = "worktree"
		}
		if err = s.admissionMutate(ctx, run.RunID, func(r *runDoc) error {
			if r.Isolation != "" {
				return errNoChange
			}
			r.Isolation = mode
			if found {
				r.WorktreeBase = &base
			}
			r.touch()
			return nil
		}); err != nil {
			return nil, err
		}
		run.Isolation = mode
		if found {
			run.WorktreeBase = &base
		}
		s.admissionLogger(ctx).Info("DAG worktree isolation decided", "module", "dag", "receipt", true, "run_id", run.RunID, "isolation", mode,
			"workspace", run.Workspace.Selection.Path, "base_ref", base.Ref, "base_commit", base.Commit)
	}
	if run.Isolation != "worktree" || run.WorktreeBase == nil {
		return nil, nil
	}
	root, err := gitworktree.RootFor(s.homes.Files.Root())
	if err != nil {
		return nil, err
	}
	name := fmt.Sprintf("%s-%.8s-a%d", unsafeName.ReplaceAllString(task.Key, "_"), task.ID, ordinal)
	if queued != nil {
		name += fmt.Sprintf("-%.12s", unsafeName.ReplaceAllString(string(queued.queued.AttemptID), "_"))
	}
	starts := 0
	if h := task.WorktreeHold; h != nil {
		starts = h.Starts
	}
	// A start that failed or was cut off may have left its folder or branch.
	// Those stay and this start takes the next free name. What cannot be read
	// here fails the add below, which says why.
	var path, branch string
	for first := name; ; starts++ {
		if starts > 0 {
			name = fmt.Sprintf("%s-s%d", first, starts+1)
		}
		path = filepath.Join(root, string(run.RunID), name)
		branch = fmt.Sprintf("gormlin/%s/%s", run.RunID, name)
		_, statErr := os.Lstat(path)
		tip, _ := gitworktree.BranchTip(ctx, s.admissionLogger(ctx), run.WorktreeBase.Repo, branch)
		if statErr != nil && tip == "" {
			break
		}
	}
	start, parents, err := s.worktreeStart(ctx, run, task)
	if err != nil {
		return nil, err
	}
	base := *run.WorktreeBase
	base.Commit = start
	if len(actions) > 0 && actions[0] != nil {
		if err := actions[0].beginWorktree(base.Repo, base.Ref, base.Commit, path, branch); err != nil {
			return nil, err
		}
	}
	if queued != nil {
		if err := s.checkpointQueuedGit(ctx, queued, path, branch, start); err != nil {
			return nil, err
		}
	}
	if err := s.registerCheckoutUse("", path); err != nil {
		return nil, err
	}
	wt, err := gitworktree.Create(ctx, s.admissionLogger(ctx), base, path, branch)
	if err != nil && errors.Is(ctx.Err(), context.Canceled) {
		return nil, worktreeNotMade{errors.Join(ctx.Err(), err)} // the host is closing: the task stays ready for the next start
	}
	if err != nil {
		return nil, worktreeNotMade{err}
	}
	parentCommits, outcomes := startSummary(parents)
	s.admissionLogger(ctx).Info("DAG worktree created", "module", "dag", "receipt", true, "run_id", run.RunID, "task_id", task.ID, "task", task.Key, "attempt_ordinal", ordinal,
		"branch", wt.Branch, "path", wt.Path, "path_length", gitworktree.PathLength(wt.Path), "worktrees_root", root, "base_commit", run.WorktreeBase.Commit,
		"start_commit", start, "parent_commits", parentCommits, "merge_outcome", outcomes)
	return &worktreeDoc{Path: wt.Path, Branch: wt.Branch, State: "active", StartCommit: start}, nil
}

// discardWorktree removes a worktree whose admission failed before any worker
// ran in it, together with its empty branch, so the attempt can be admitted again.
func (s *Store) discardWorktree(ctx context.Context, run *runDoc, wt *worktreeDoc, cause error) error {
	if wt == nil {
		return nil
	}
	err := gitworktree.Discard(ctx, s.admissionLogger(ctx), run.WorktreeBase.Repo, wt.Path, wt.Branch, wt.start(run))
	if err != nil {
		s.admissionLogger(ctx).Warn("DAG worktree discard failed after failed admission", "module", "dag", "run_id", run.RunID, "branch", wt.Branch, "path", wt.Path,
			"admission_cause", cause.Error(), "discard_error", err, "effect", "worktree cleanup incomplete or unconfirmed; inspect the original path and branch")
		return err
	}
	s.admissionLogger(ctx).Info("DAG worktree discarded after failed admission", "module", "dag", "run_id", run.RunID, "branch", wt.Branch, "path", wt.Path,
		"admission_cause", cause.Error(), "receipt", true)
	return nil
}

// WorktreeOf reports the worktree an attempt edits in, or nil when it has none.
func (s *Store) WorktreeOf(runID, taskID, attemptID seam.OpaqueID) (*seam.WorktreeOrigin, error) {
	var out *seam.WorktreeOrigin
	err := s.read(runID, func(r *runDoc) error {
		t, a := r.attempt(attemptID)
		if t == nil || a == nil || t.ID != taskID || t.Current != attemptID || r.StopRequested || a.CancelRequested {
			return invalid("worktree_owner_changed", "The requested task no longer owns a current unstopped worktree attempt.")
		}
		if a.Worktree == nil {
			return nil
		}
		if r.WorktreeBase == nil {
			return invalid("worktree_base", "A worktree attempt has no recorded run base.")
		}
		out = &seam.WorktreeOrigin{Repo: r.WorktreeBase.Repo, CommonDir: r.WorktreeBase.CommonDir, BaseRef: r.WorktreeBase.Ref, BaseCommit: r.WorktreeBase.Commit, Path: a.Worktree.Path, Branch: a.Worktree.Branch}
		return nil
	})
	return out, err
}

// WorktreeOfAttempt returns retained branch identity for run artifacts, even
// after the attempt is no longer current or its checkout has been removed.
func (s *Store) WorktreeOfAttempt(ctx context.Context, runID, taskID, attemptID seam.OpaqueID) (*seam.WorktreeOrigin, error) {
	var out *seam.WorktreeOrigin
	err := s.read(runID, func(r *runDoc) error {
		t, a := r.attempt(attemptID)
		if t == nil || t.ID != taskID || a == nil {
			return invalid("worktree_attempt_missing", "The artifact attempt has no retained worktree identity.")
		}
		if a.Worktree == nil {
			return nil
		}
		if r.WorktreeBase == nil {
			return invalid("worktree_base", "A worktree attempt has no recorded run base.")
		}
		out = &seam.WorktreeOrigin{Repo: r.WorktreeBase.Repo, CommonDir: r.WorktreeBase.CommonDir, BaseRef: r.WorktreeBase.Ref, BaseCommit: r.WorktreeBase.Commit, Path: a.Worktree.Path, Branch: a.Worktree.Branch, AttemptTerminal: terminalAttempt(a.State)}
		return nil
	})
	return out, err
}
