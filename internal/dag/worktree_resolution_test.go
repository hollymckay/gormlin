package dag

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"

	"testing"

	"github.com/jeffpierce/gormlin/internal/gitworktree"
	"github.com/jeffpierce/gormlin/internal/seam"
)

type mergeResolutionFixture struct {
	offerFixture // reuses the local Git command helper
	dep          *taskDoc
	key          MergeConflictKey
	qualify      MergeConflictQualifier
}

func newMergeResolutionFixture(t *testing.T, chained bool) *mergeResolutionFixture {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git unavailable")
	}
	log := slog.New(slog.DiscardHandler)
	h, err := openDAGTestHomes(t, log)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = h.Close() })
	f := &mergeResolutionFixture{offerFixture: offerFixture{t: t, ctx: context.Background(), repo: t.TempDir(), store: &Store{homes: h, log: log}}}
	git := func(args ...string) string { return f.git(f.repo, args...) }
	write := func(file, value string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(f.repo, file), []byte(value+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		git("add", "--", file)
		git("commit", "-qm", value)
	}
	git("init", "-qb", "main")
	git("config", "core.autocrlf", "false")
	write("clash.txt", "base")
	base := gitworktree.Base{Repo: f.repo, Ref: "refs/heads/main", Commit: git("rev-parse", "HEAD")}
	f.dep = &taskDoc{ID: "dependent", Key: "dependent", State: "ready"}
	parent := seam.ConversationCoordinate{ConversationID: "owner-conversation", StandingAgentID: "owner-agent", HeadID: "owner-head", Generation: 7}
	f.run = &runDoc{RunID: "run", Principal: "owner", Parent: parent, GoalID: "goal", GoalRevision: 3, State: "running",
		CreatedAt: now(), WorktreeBase: &base, Tasks: []*taskDoc{f.dep}, Isolation: "worktree",
		Workspace: &seam.DAGRunWorkspace{Selection: seam.AcceptedWorkspace{Path: f.repo}}}
	expectedOwner := MergeConflictOwner{Principal: "owner", Parent: parent, GoalID: "goal", GoalRevision: 3}
	f.qualify = func(_ context.Context, owner MergeConflictOwner) error {
		if owner != expectedOwner {
			return errors.New("unexpected orchestrator coordinate")
		}
		return nil
	}
	makeTip := func(name, file string) {
		t.Helper()
		git("switch", "-qc", name, base.Commit)
		write(file, name)
		id := seam.OpaqueID(name)
		p := &taskDoc{ID: id, Key: name, State: "completed", Current: "attempt-" + id}
		p.Attempts = []*attemptDoc{{ID: p.Current, State: "completed", Worktree: &worktreeDoc{Branch: name}}}
		f.run.Tasks = append(f.run.Tasks, p)
		f.run.Edges = append(f.run.Edges, edgeDoc{Parent: id, Child: f.dep.ID})
	}
	makeTip("first", "clash.txt")
	makeTip("second", "second.txt")
	makeTip("conflicting", "clash.txt")
	makeTip("later", "later.txt")
	if chained {
		makeTip("conflicting-again", "clash.txt")
	}
	git("switch", "-q", "main")
	if err := f.store.insert(f.run); err != nil {
		t.Fatal(err)
	}
	_, _, err = f.store.worktreeStart(f.ctx, f.run, f.dep)
	var conflict *mergeConflictRefusal
	if !errors.As(err, &conflict) || conflict.record.ConflictIndex != 2 {
		t.Fatalf("expected conflict after synthetic prefix: %v", err)
	}
	if err := f.store.retainMergeConflict(f.ctx, f.run.RunID, f.dep.ID, conflict); err != nil {
		t.Fatal(err)
	}
	f.key = MergeConflictKey{RunID: f.run.RunID, TaskID: f.dep.ID, HoldID: conflict.record.ID}
	return f
}

func (f *mergeResolutionFixture) resolution(key MergeConflictKey, branch string) MergeResolution {
	f.t.Helper()
	s, err := f.store.ReadMergeConflict(f.ctx, key, f.qualify)
	if err != nil {
		f.t.Fatal(err)
	}
	tree := f.git(f.repo, "rev-parse", s.Pair.Into+"^{tree}")
	commit := f.git(f.repo, "commit-tree", tree, "-p", s.Pair.Into, "-p", s.Pair.Tip, "-m", branch)
	f.git(f.repo, "branch", branch, commit)
	return MergeResolution{MergeConflictKey: key, Into: s.Pair.Into, Tip: s.Pair.Tip, Commit: commit, OperationID: seam.OpaqueID(branch)}
}
