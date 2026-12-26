package review

import (
	"context"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jeffpierce/gormlin/internal/gitworktree"
	"github.com/jeffpierce/gormlin/internal/homes"
	"github.com/jeffpierce/gormlin/internal/jobfiles"
	"github.com/jeffpierce/gormlin/internal/seam"
)

type worktreeFixture struct {
	t        *testing.T
	ctx      context.Context
	repo     string
	base     gitworktree.Base
	store    *Store
	worktree gitworktree.Worktree
}

func (f *worktreeFixture) git(dir string, args ...string) string {
	f.t.Helper()
	out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).CombinedOutput()
	if err != nil {
		f.t.Fatalf("git %v: %v: %s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func (f *worktreeFixture) write(dir, name, content string) {
	f.t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o600); err != nil {
		f.t.Fatal(err)
	}
}

// newWorktreeFixture builds a real repository with one commit and a worktree
// created the way the DAG creates one for an attempt.
func newWorktreeFixture(t *testing.T) *worktreeFixture {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git unavailable")
	}
	log := slog.Default()
	f := &worktreeFixture{t: t, ctx: context.Background(), repo: t.TempDir()}
	f.git(f.repo, "init", "--quiet", "-b", "main")
	f.git(f.repo, "config", "user.name", "Fixture")
	f.git(f.repo, "config", "user.email", "fixture@example.invalid")
	f.git(f.repo, "config", "core.autocrlf", "false")
	f.write(f.repo, "shared.txt", "line one\nline two\n")
	f.git(f.repo, "add", "--", "shared.txt")
	f.git(f.repo, "-c", "commit.gpgsign=false", "commit", "--quiet", "-m", "base")
	base, found, err := gitworktree.Inspect(f.ctx, log, f.repo)
	if err != nil || !found {
		t.Fatalf("inspect: found=%v err=%v", found, err)
	}
	f.base = base
	f.worktree, err = gitworktree.Create(f.ctx, log, base, filepath.Join(t.TempDir(), "wt"), "gormlin/run1/task1-a1")
	if err != nil {
		t.Fatal(err)
	}
	h, err := homes.Open(t.TempDir(), log)
	if err != nil {
		t.Fatal(err)
	}
	if err = h.Jobs.Write(jobfiles.Job{ID: "run1", Kind: "dag", Title: "run", State: "running", CreatedAt: time.Now().UTC(), Body: []byte("{}")}); err != nil {
		t.Fatal(err)
	}
	f.store = NewStore(h, nil, log)
	return f
}

func (f *worktreeFixture) offer() Proposal {
	f.t.Helper()
	id, err := f.store.OfferWorktree(f.ctx, seam.WorktreeOffer{Principal: "p", RunID: "run1", TaskID: "task1", AttemptID: "att1", StandingAgentID: "agent", Intent: "Edit shared",
		Worktree: seam.WorktreeOrigin{Repo: f.base.Repo, BaseRef: f.base.Ref, BaseCommit: f.base.Commit, Path: f.worktree.Path, Branch: f.worktree.Branch}})
	if err != nil || id == "" {
		f.t.Fatalf("offer: id=%q err=%v", id, err)
	}
	p, err := f.store.Read(f.ctx, seam.SurfaceEndpoint{PrincipalID: "p"}, id)
	if err != nil {
		f.t.Fatal(err)
	}
	return p
}

// land is the host's landing path for a worktree changeset: the approved bytes
// become a commit on the task branch, then settleWorktree merges and cleans up.
func (f *worktreeFixture) land(p Proposal) (LandingReceipt, string, string, string) {
	f.t.Helper()
	receipt, err := LandWithCoAuthors(f.ctx, p, nil, func(LandingReceipt) error { return nil })
	if err != nil {
		f.t.Fatalf("task-branch landing: %v", err)
	}
	state, proposalState, cause := settleWorktree(f.ctx, slog.Default(), p, &receipt)
	return receipt, state, proposalState, cause
}

// A worker that commits in its worktree (the 2026-11-03 witness) gets one
// changeset of everything since the run base, committed or not, and landing
// carries it to the base branch with the worker's commits in the history.
func TestWorktreeCommittedWorkReviewLand(t *testing.T) {
	f := newWorktreeFixture(t)
	f.write(f.worktree.Path, "a.txt", "committed by the worker\n")
	f.git(f.worktree.Path, "add", "--", "a.txt")
	f.git(f.worktree.Path, "rm", "--quiet", "--", "shared.txt")
	f.git(f.worktree.Path, "-c", "commit.gpgsign=false", "commit", "--quiet", "-m", "add a.txt, delete shared.txt")
	workerCommit := f.git(f.worktree.Path, "rev-parse", "HEAD")
	f.write(f.worktree.Path, "b.txt", "left uncommitted\n")
	p := f.offer()
	if p.Snapshot.BaseCommit != f.base.Commit || p.Snapshot.HeadCommit != workerCommit {
		t.Fatalf("snapshot base=%s head=%s, want base %s head %s", p.Snapshot.BaseCommit, p.Snapshot.HeadCommit, f.base.Commit, workerCommit)
	}
	disposition := map[string]string{}
	for _, file := range project(p).Files {
		disposition[file.Path] = string(file.Disposition)
	}
	if len(disposition) != 3 || disposition["a.txt"] != "added" || disposition["b.txt"] != "added" || disposition["shared.txt"] != "deleted" {
		t.Fatalf("changeset files %v, want a.txt and b.txt added, shared.txt deleted", disposition)
	}
	receipt, err := LandWithCoAuthors(f.ctx, p, nil, func(LandingReceipt) error { return nil })
	if err != nil {
		t.Fatalf("task-branch landing: %v", err)
	}
	if observed, err := ObserveLanding(f.ctx, p, receipt); err != nil || observed.State != "merge_available" {
		t.Fatalf("landing observation %+v err=%v", observed, err)
	}
	state, proposalState, cause := settleWorktree(f.ctx, slog.Default(), p, &receipt)
	if state != "completed" || proposalState != "landed" || cause != "" {
		t.Fatalf("landing outcome state=%s proposal=%s cause=%q", state, proposalState, cause)
	}
	f.git(f.repo, "merge-base", "--is-ancestor", workerCommit, "HEAD")
	for name, want := range map[string]string{"a.txt": "committed by the worker\n", "b.txt": "left uncommitted\n"} {
		if data, err := os.ReadFile(filepath.Join(f.repo, name)); err != nil || string(data) != want {
			t.Fatalf("base checkout %s: %v %q", name, err, data)
		}
	}
	if _, err := os.Stat(filepath.Join(f.repo, "shared.txt")); !os.IsNotExist(err) {
		t.Fatalf("the worker's committed deletion did not land: %v", err)
	}
}
