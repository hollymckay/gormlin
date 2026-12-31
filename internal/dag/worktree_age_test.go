package dag

import (
	"context"
	"encoding/json"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jeffpierce/gormlin/internal/gitworktree"
	"github.com/jeffpierce/gormlin/internal/homes"
	"github.com/jeffpierce/gormlin/internal/jobfiles"
	"github.com/jeffpierce/gormlin/internal/seam"
)

// ageFixture is one data root, one repository and any number of DAG runs, each
// with one real worker checkout holding one committed change.
type ageFixture struct {
	t       *testing.T
	ctx     context.Context
	store   *Store
	base    gitworktree.Base
	root    string
	logText *strings.Builder
}

type ageRun struct {
	run, task, attempt string // states
	ended              time.Duration
	legacy, stop, hold bool // legacy: no EndedAt, only an old log line
}

func newAgeFixture(t *testing.T) *ageFixture {
	t.Helper()
	ctx := context.Background()
	logText := &strings.Builder{}
	level := slog.LevelInfo
	if os.Getenv("GORMLIN_WTSWEEP_TIMING") != "" {
		level = slog.LevelDebug // the timing test sums the "git invoked" lines by verb
	}
	logger := slog.New(slog.NewTextHandler(logText, &slog.HandlerOptions{Level: level}))
	h, err := homes.Open(t.TempDir(), logger)
	if err != nil {
		t.Fatal(err)
	}
	repo := t.TempDir()
	cleanupGit(t, repo, "init", "--quiet", "-b", "main")
	cleanupWrite(t, filepath.Join(repo, "base.txt"), "base\n")
	cleanupWrite(t, filepath.Join(repo, ".gitignore"), "node_modules\nout/\n")
	cleanupGit(t, repo, "add", "--", "base.txt", ".gitignore")
	cleanupGit(t, repo, "-c", "user.name=worker", "-c", "user.email=worker@example.invalid", "commit", "--quiet", "-m", "base")
	base, found, err := gitworktree.Inspect(ctx, logger, repo)
	if err != nil || !found {
		t.Fatalf("inspect base: found=%v err=%v", found, err)
	}
	root, err := gitworktree.RootFor(h.Files.Root())
	if err != nil {
		t.Fatal(err)
	}
	store := &Store{homes: h, log: logger}
	store.SetWorktreeCleanupReview(cleanupReviewGate(false)) // every changeset is still open in Review
	store.SetCommandJobActivityReader(cleanupActivityReader{})
	return &ageFixture{t: t, ctx: ctx, store: store, base: base, root: root, logText: logText}
}

// add writes run id with one checkout and returns its path, branch and the commit on it.
func (f *ageFixture) add(id string, r ageRun) (string, string, string) {
	t := f.t
	t.Helper()
	path, branch := filepath.Join(f.root, id, "task-a1"), "gormlin/"+id+"/task-a1"
	if _, err := gitworktree.Create(f.ctx, nil, f.base, path, branch); err != nil {
		t.Fatal(err)
	}
	cleanupWrite(t, filepath.Join(path, "change-"+id+".txt"), "work of "+id+"\n")
	cleanupGit(t, path, "add", "--", "change-"+id+".txt")
	cleanupGit(t, path, "-c", "user.name=worker", "-c", "user.email=worker@example.invalid", "commit", "--quiet", "-m", "change "+id)
	commit := cleanupGit(t, path, "rev-parse", "HEAD")
	at := time.Now().UTC().Add(-r.ended).Format(time.RFC3339Nano)
	created := time.Now().UTC().Add(-r.ended - time.Hour).Format(time.RFC3339Nano)
	attempt := &attemptDoc{ID: seam.OpaqueID("a-" + id), State: r.attempt, ConfigRevision: 1, CreatedAt: created,
		CancelRequested: r.stop, Worktree: &worktreeDoc{Path: path, Branch: branch, State: "offered"}}
	run := &runDoc{RunID: seam.OpaqueID(id), State: r.run, CreatedAt: created, EndedAt: at, StopRequested: r.stop, Isolation: "worktree", WorktreeBase: &f.base,
		Tasks: []*taskDoc{{ID: seam.OpaqueID("t-" + id), Key: "task", State: r.task, Current: attempt.ID, Attempts: []*attemptDoc{attempt}}}}
	if r.legacy {
		run.EndedAt, run.Logs = "", []logDoc{{Sequence: 1, Event: "attempt_finished", CreatedAt: at}}
	}
	if r.hold {
		run.Holds = []*holdDoc{{ID: "h-" + seam.OpaqueID(id), AttemptID: attempt.ID, State: holdOpen, CreatedAt: created}}
	}
	body, err := json.Marshal(run)
	if err != nil {
		t.Fatal(err)
	}
	job := jobfiles.Job{ID: id, Kind: kindDAG, State: jobfiles.StateDone, CreatedAt: time.Now().UTC(), Body: body}
	if job.RecoveryPending, err = LegacyRecoveryPending(job); err != nil {
		t.Fatal(err)
	}
	if err = PrepareLegacyCheckouts(f.store.homes.Files, job); err != nil {
		t.Fatal(err)
	}
	if err = f.store.homes.Jobs.Write(job); err != nil {
		t.Fatal(err)
	}
	return path, branch, commit
}

func (f *ageFixture) sweep() {
	f.t.Helper()
	if err := FinishLegacyCheckouts(f.store.homes.Files); err != nil {
		f.t.Fatal(err)
	}
	if err := f.store.SweepWorktrees(f.ctx, 24*time.Hour, "test"); err != nil {
		f.t.Fatal(err)
	}
}

func (f *ageFixture) receipt() string {
	for _, line := range strings.Split(f.logText.String(), "\n") {
		if strings.Contains(line, `msg="DAG worktree sweep complete"`) {
			return line
		}
	}
	f.t.Fatalf("no sweep receipt in log:\n%s", f.logText.String())
	return ""
}

func exists(path string) bool { _, err := os.Lstat(path); return err == nil }

// The policy Jeff approved: a run that ended over a day ago loses its clean
// checkouts (branch and commit kept, even with its review still open); nothing
// of a recent, running, held or not-settled run is touched; a dirty one stays
// and is named in the receipt.
func TestAgePolicyRemovesOnlyOldSettledCleanCheckouts(t *testing.T) {
	f := newAgeFixture(t)
	old := ageRun{run: "completed", task: "completed", attempt: "completed", ended: 48 * time.Hour}
	oldPath, oldBranch, oldCommit := f.add("old-done", old)
	legacyPath, _, _ := f.add("old-legacy", ageRun{run: "failed", task: "failed", attempt: "failed", ended: 30 * time.Hour, legacy: true})
	stoppedPath, _, _ := f.add("old-stopped", ageRun{run: "cancelled", task: "cancelled", attempt: "cancelled", ended: 72 * time.Hour, stop: true})
	recentPath, _, _ := f.add("recent-done", ageRun{run: "completed", task: "completed", attempt: "completed", ended: time.Hour})
	runningPath, _, _ := f.add("running", ageRun{run: "running", task: "running", attempt: "running", ended: 96 * time.Hour})
	heldPath, _, _ := f.add("held", ageRun{run: "held", task: "held", attempt: "running", ended: 96 * time.Hour, hold: true})
	zombiePath, _, _ := f.add("stop-unsettled", ageRun{run: "running", task: "cancelled", attempt: "running", ended: 96 * time.Hour, stop: true})
	livePath, _, _ := f.add("cancelled-live-attempt", ageRun{run: "cancelled", task: "cancelled", attempt: "running", ended: 96 * time.Hour, stop: true})
	dirtyPath, _, _ := f.add("old-dirty", old)
	cleanupWrite(t, filepath.Join(dirtyPath, "unsaved-notes.txt"), "not committed\n")
	// Ignored output no longer keeps an old checkout.
	if err := os.MkdirAll(filepath.Join(oldPath, "node_modules", "pkg"), 0o755); err != nil {
		t.Fatal(err)
	}
	cleanupWrite(t, filepath.Join(oldPath, "node_modules", "pkg", "index.js"), strings.Repeat("x", 4096))

	f.sweep()

	for _, gone := range []string{oldPath, legacyPath, stoppedPath} {
		if exists(gone) {
			t.Errorf("old settled clean checkout kept: %s", gone)
		}
	}
	for _, kept := range []string{recentPath, runningPath, heldPath, zombiePath, livePath, dirtyPath} {
		if !exists(kept) {
			t.Errorf("checkout removed that must stay: %s", kept)
		}
	}
	if tip := cleanupGit(t, f.base.Repo, "rev-parse", "refs/heads/"+oldBranch); tip != oldCommit {
		t.Fatalf("branch %s = %q, want %s", oldBranch, tip, oldCommit)
	}
	if got := cleanupGit(t, f.base.Repo, "cat-file", "-t", oldCommit); got != "commit" {
		t.Fatalf("commit %s unreachable: %q", oldCommit, got)
	}
	if list := cleanupGit(t, f.base.Repo, "worktree", "list", "--porcelain"); strings.Contains(list, "old-done") {
		t.Fatalf("git still lists the removed worktree:\n%s", list)
	}
	if exists(filepath.Join(f.root, "old-done")) {
		t.Fatal("empty run folder not removed")
	}
	run, err := f.store.copyRun("old-done")
	if err != nil || run.Tasks[0].Attempts[0].Worktree.State != "removed" {
		t.Fatalf("record not marked removed: %+v err=%v", run.Tasks[0].Attempts[0].Worktree, err)
	}
	receipt := f.receipt()
	t.Logf("receipt: %s", receipt)
	for _, want := range []string{"removed=3", "removed_open_review=3", "kept_dirty_count=1", "kept_recent=1", "skipped_unsettled=4", "stuck=0", "receipt=true"} {
		if !strings.Contains(receipt, want) {
			t.Errorf("receipt lacks %s", want)
		}
	}
	if !strings.Contains(receipt, dirtyPath) || strings.Contains(receipt, "bytes_freed=0 ") {
		t.Errorf("receipt must list the dirty checkout and count freed bytes: %s", receipt)
	}
}
