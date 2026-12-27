// Package gitworktree runs the git operations behind DAG worker isolation:
// one worktree and branch per worker attempt, started at the run's base commit
// or, for a dependent task, at its predecessors' code (ResolveStart), and the
// merge of a landed task branch onto the base branch.
package gitworktree

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"strings"
	"time"

	"github.com/jeffpierce/gormlin/internal/hostgit"
	"github.com/jeffpierce/gormlin/internal/seam"
)

const gitTimeout = 60 * time.Second

// Code is the typed cause of every failure here, so a caller reads the cause
// from the error and never from git's stderr.
const Code seam.Code = "ERR-WORKTREE"

func fail(typ, msg string, args ...any) error {
	return seam.TypedError{Code: Code, Phase: seam.PhaseValidation, Retryability: seam.RetryNever, Fallback: seam.FallbackNever,
		Resumption: seam.ResumptionNone, Presentation: seam.PresentationUserAction, Message: fmt.Sprintf(msg, args...),
		UnderlyingCause: seam.UnderlyingCause{Source: "internal/gitworktree", Type: typ}}
}

// run executes one git command in dir and returns trimmed stdout. A failure
// carries git's bounded stderr, because that is the only statement of cause.
func run(ctx context.Context, log *slog.Logger, dir string, args ...string) (string, error) {
	out, err := runRaw(ctx, log, dir, args...)
	return strings.TrimSpace(out), err
}

// runRaw is run without trimming, for NUL-separated output whose first byte may be a space.
func runRaw(ctx context.Context, log *slog.Logger, dir string, args ...string) (string, error) {
	return runRawEnv(ctx, log, dir, nil, args...)
}

func runRawEnv(ctx context.Context, log *slog.Logger, dir string, env []string, args ...string) (string, error) {
	return runRequest(ctx, log, hostgit.Request{Dir: dir, Env: env, Args: args})
}

func runRequest(ctx context.Context, log *slog.Logger, request hostgit.Request) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, gitTimeout)
	defer cancel()
	verbArgs := request.Args
	if verbArgs[0] == "--no-replace-objects" {
		verbArgs = verbArgs[1:]
	}
	for verbArgs[0] == "-c" {
		verbArgs = verbArgs[2:]
	}
	verb := verbArgs[0]
	// Long paths on for every command: a repository file deep enough to cross
	// the Windows 260-character limit under a worktree folder would otherwise
	// fail add, status and remove of that same worktree. Other systems ignore it.
	request.Args = append([]string{"-c", "core.longpaths=true"}, request.Args...)
	request.Env = append([]string{"LC_ALL=C", "LANG=C"}, request.Env...)
	request.Log = log
	started := time.Now()
	result, err := hostgit.Run(ctx, request)
	if log != nil {
		log.Debug("git invoked", "module", "gitworktree", "dir", request.Dir, "verb", verb, "duration_ms", time.Since(started).Milliseconds(), "ok", err == nil)
	}
	if err != nil {
		stderr := result.Stderr
		if len(stderr) > 1024 {
			stderr = stderr[:1024]
		}
		return string(result.Stdout), &commandError{verb: verb, cause: err, stderr: stderr}
	}
	return string(result.Stdout), nil
}

// Base is the repository state a run's worktrees branch from.
type Base struct {
	Repo   string `json:"repo"`   // top level of the checkout the run was started in
	Ref    string `json:"ref"`    // checked-out branch, e.g. refs/heads/main
	Commit string `json:"commit"` // HEAD of that branch when the run first needed a worktree
	// CommonDir is the repository's shared git directory. Unlike Repo, which can
	// be a worker checkout that cleanup later removes, it outlives every linked
	// checkout, so branch reads can always go through it. Empty on runs recorded
	// before it existed.
	CommonDir string `json:"common_dir,omitempty"`
}

// Inspect reports the Base of the git checkout containing dir. found is false
// when dir is not inside a git work tree (no isolation is possible or needed).
// A checkout with a detached HEAD is an error: there is no base branch to land on.
func Inspect(ctx context.Context, log *slog.Logger, dir string) (base Base, found bool, err error) {
	info, statErr := os.Stat(dir)
	if statErr != nil {
		return Base{}, false, discoveryFailure(dir, "workspace_unavailable", statErr)
	}
	if !info.IsDir() {
		return Base{}, false, fail("workspace_not_directory", "The run workspace %q is not a directory.", dir)
	}
	top, err := run(ctx, log, dir, "rev-parse", "--show-toplevel")
	if err != nil {
		if notRepository(err) {
			if markerErr := noRepositoryMarkers(dir); markerErr == nil {
				return Base{}, false, nil
			} else {
				err = fmt.Errorf("%w; repository marker check: %w", err, markerErr)
			}
		}
		return Base{}, false, discoveryFailure(dir, "repository_discovery", err)
	}
	ref, err := run(ctx, log, top, "symbolic-ref", "--quiet", "HEAD")
	if err != nil {
		// git symbolic-ref --quiet HEAD exits 1 exactly when HEAD is detached:
		// there is no branch to name, so say that instead of git's bare status.
		var command *commandError
		var exit *exec.ExitError
		if errors.As(err, &command) && errors.As(command.cause, &exit) && exit.ExitCode() == 1 {
			return Base{}, false, fail("detached_head", "The workspace %q is not on a branch (detached HEAD). Check out a branch there, then start the run again.", top)
		}
		return Base{}, false, discoveryFailure(top, "branch_discovery", err)
	}
	commit, err := run(ctx, log, top, "rev-parse", "--verify", "HEAD^{commit}")
	if err != nil {
		return Base{}, false, discoveryFailure(top, "base_commit_discovery", err)
	}
	common, err := commonDir(top)
	if err != nil {
		return Base{}, false, discoveryFailure(top, "git_common_dir", err)
	}
	return Base{Repo: top, Ref: ref, Commit: commit, CommonDir: common}, true, nil
}
