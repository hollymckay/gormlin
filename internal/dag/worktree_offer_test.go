package dag

import (
	"context"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jeffpierce/gormlin/internal/gitworktree"
	"github.com/jeffpierce/gormlin/internal/jobfiles"
	"github.com/jeffpierce/gormlin/internal/review"
	"github.com/jeffpierce/gormlin/internal/seam"
)

// offerFixture is one finished attempt in a real throwaway repository: a
// worktree made the way provisionWorktree makes one, and review's real
// offerer behind the DAG store.
type offerFixture struct {
	t       *testing.T
	ctx     context.Context
	repo    string
	store   *Store
	reviews *review.Store
	run     *runDoc
	task    *taskDoc
	attempt *attemptDoc
}

func (f *offerFixture) git(dir string, args ...string) string {
	f.t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir, "-c", "user.name=w", "-c", "user.email=w@example.invalid", "-c", "commit.gpgsign=false"}, args...)...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		f.t.Fatalf("git %v: %v: %s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func (f *offerFixture) write(name, content string) {
	f.t.Helper()
	if err := os.WriteFile(filepath.Join(f.attempt.Worktree.Path, name), []byte(content), 0o600); err != nil {
		f.t.Fatal(err)
	}
}

func (f *offerFixture) branchExists() bool {
	return f.git(f.repo, "branch", "--list", f.attempt.Worktree.Branch) != ""
}

func (f *offerFixture) worktreeExists() bool {
	_, err := os.Stat(f.attempt.Worktree.Path)
	return err == nil
}

func newOfferFixture(t *testing.T) *offerFixture {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git unavailable")
	}
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	f := &offerFixture{t: t, ctx: context.Background(), repo: t.TempDir()}
	f.git(f.repo, "init", "--quiet", "-b", "main")
	f.git(f.repo, "config", "core.autocrlf", "false")
	if err := os.WriteFile(filepath.Join(f.repo, "keep.txt"), []byte("base\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	f.git(f.repo, "add", "--", "keep.txt")
	f.git(f.repo, "commit", "--quiet", "-m", "base")
	base, found, err := gitworktree.Inspect(f.ctx, log, f.repo)
	if err != nil || !found {
		t.Fatalf("inspect: found=%v err=%v", found, err)
	}
	f.repo = base.Repo
	wt, err := gitworktree.Create(f.ctx, log, base, filepath.Join(t.TempDir(), "wt"), "gormlin/run1/alpha-a1")
	if err != nil {
		t.Fatal(err)
	}
	h, err := openDAGTestHomes(t, log)
	if err != nil {
		t.Fatal(err)
	}
	if err = h.Jobs.Write(jobfiles.Job{ID: "run1", Kind: "dag", Title: "run", State: "running", CreatedAt: time.Now().UTC(), Body: []byte("{}")}); err != nil {
		t.Fatal(err)
	}
	f.reviews = review.NewStore(h, nil, log)
	f.store = &Store{log: log, offerer: f.reviews}
	f.run = &runDoc{RunID: "run1", Principal: "p", Title: "run", Isolation: "worktree", WorktreeBase: &base}
	f.task = &taskDoc{ID: "task1", Key: "alpha", Spec: seam.DAGTaskSpec{Title: "alpha"}, Current: "att1"}
	f.attempt = &attemptDoc{ID: "att1", State: "completed", Admission: &seam.ChildAdmission{},
		Worktree: &worktreeDoc{Path: wt.Path, Branch: wt.Branch, State: "active"}}
	return f
}

func (f *offerFixture) proposalPaths(id seam.OpaqueID) []string {
	f.t.Helper()
	p, err := f.reviews.Read(f.ctx, seam.SurfaceEndpoint{PrincipalID: "p"}, id)
	if err != nil {
		f.t.Fatal(err)
	}
	var paths []string
	for _, file := range p.Snapshot.Files {
		paths = append(paths, file.Path)
	}
	return paths
}

// The 2026-11-03 witness: a worker that commits its work in the worktree must
// get a changeset, and its branch must survive the task end.
func TestTaskEndOffersCommittedWork(t *testing.T) {
	f := newOfferFixture(t)
	f.write("a.txt", "alpha\n")
	f.git(f.attempt.Worktree.Path, "add", "a.txt")
	f.git(f.attempt.Worktree.Path, "commit", "--quiet", "-m", "add a.txt")
	tip := f.git(f.attempt.Worktree.Path, "rev-parse", "HEAD")
	state, proposal, cause := f.store.offerOne(f.ctx, f.run, f.task, f.attempt)
	if state != "offered" || proposal == "" || cause != nil {
		t.Fatalf("committed work: state=%s proposal=%q cause=%v", state, proposal, cause)
	}
	if paths := f.proposalPaths(proposal); len(paths) != 1 || paths[0] != "a.txt" {
		t.Fatalf("changeset paths %v, want [a.txt]", paths)
	}
	if !f.branchExists() || f.git(f.repo, "rev-parse", f.attempt.Worktree.Branch) != tip {
		t.Fatal("the branch holding the worker's commit must be kept at its tip")
	}
}
