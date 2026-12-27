package review

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/jeffpierce/gormlin/internal/hostgit/hostgittest"
	"github.com/jeffpierce/gormlin/internal/seam"
)

// effectHost holds one captured change of a.txt whose contents are only in the
// run's review file. No executor runs: work does the queued effect. Both the
// command and the effect start with the contents let go.
func effectHost(t *testing.T) (repo *hostgittest.Repo, command func(seam.ReviewCommandAction) seam.ReviewActionReceipt, work, move func(string)) {
	t.Helper()
	ctx := context.Background()
	repo = hostgittest.New(t)
	repo.Write("a.txt", "two\n")
	snap, err := Capture(ctx, repo.Dir, []string{"a.txt"})
	if err != nil {
		t.Fatal(err)
	}
	store := fileRowStore(t, Proposal{ID: "prop1", RunID: "run1", Intent: "Change a", State: "proposed", Revision: 1, Snapshot: snap})
	h := &Host{Store: store, ctx: ctx, wake: make(chan struct{}, 1)}
	move = func(next string) {
		t.Helper()
		if err := store.book.with(func() error {
			if row := store.book.proposals[0]; row.Proposal.State != next {
				store.book.move(row, next)
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		if store.book.proposals[0].Proposal.Snapshot.Files[0].After.Content != nil {
			t.Fatal("the book still holds the file contents")
		}
	}
	move("proposed")
	command = func(action seam.ReviewCommandAction) seam.ReviewActionReceipt {
		t.Helper()
		p := store.book.proposals[0].Proposal
		receipt, err := h.Command(ctx, seam.SurfaceEndpoint{PrincipalID: "p"}, seam.ReviewCommand{CommandID: seam.OpaqueID(action),
			ProposalID: p.ID, Revision: p.Revision, Digest: p.Snapshot.Digest, Action: action})
		if err != nil || receipt.Error != "" {
			t.Fatalf("%s: %v %s", action, err, receipt.Error)
		}
		return receipt
	}
	work = func(want string) {
		t.Helper()
		task, action, p, found, err := h.claim()
		if err != nil || !found {
			t.Fatalf("no queued effect: %v", err)
		}
		if action == "revert" {
			h.executeRevert(task, p)
		} else {
			h.execute(task, p)
		}
		if a, err := store.book.actionByTask(task); err != nil || store.book.proposals[0].Proposal.State != want {
			t.Fatalf("%s left the change %s, want %s: %+v %v", action, store.book.proposals[0].Proposal.State, want, a, err)
		}
	}
	return repo, command, work, move
}

func TestLandingRevertAndRecoveryReadContentsBack(t *testing.T) {
	repo, command, work, move := effectHost(t)
	command("approve")
	work("landed")
	if got := repo.Git("show", "HEAD:a.txt"); got != "two" {
		t.Fatalf("landed %q", got)
	}
	move("interrupted")
	if got := command("reconcile"); got.State != "reconciled" {
		t.Fatalf("landing recovery: %+v", got)
	}
	command("revert")
	work("reverted")
	if got, err := os.ReadFile(filepath.Join(repo.Dir, "a.txt")); err != nil || string(got) != "one\n" {
		t.Fatalf("after the revert a.txt holds %q: %v", got, err)
	}
	move("revert_interrupted")
	if got := command("reconcile_revert"); got.State != "reconciled" {
		t.Fatalf("revert recovery: %+v", got)
	}
}

func TestCancelledLandingReadsContentsBack(t *testing.T) {
	repo, command, _, _ := effectHost(t)
	command("approve")
	if got := command("cancel_landing"); got.State != seam.ReviewActionCancelled {
		t.Fatalf("cancel: %+v", got)
	}
	if got := repo.Git("show", "HEAD:a.txt"); got != "one" {
		t.Fatalf("a cancelled landing committed %q", got)
	}
}
