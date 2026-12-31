package runartifacts

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jeffpierce/gormlin/internal/jobfiles"
	"github.com/jeffpierce/gormlin/internal/review"
	"github.com/jeffpierce/gormlin/internal/seam"
)

// "Review as one change" takes every digest from the file list the review book
// holds: it answers while the run's review file has no contents. The change
// then lands and is reverted with the contents read back from that file
// (gormlin_bugs:803).
func TestRunReviewSetNeedsNoFileContentsAndLands(t *testing.T) {
	ctx, endpoint := context.Background(), seam.SurfaceEndpoint{EndpointID: "endpoint", PrincipalID: "p", HostID: "host"}
	f := newBoundFixture(t, "a.txt", []byte("before\n"), []byte("after\n"))
	repo := f.stored.Repository
	costGit(t, repo, "config", "user.name", "Fixture")
	costGit(t, repo, "config", "user.email", "fixture@example.invalid")
	costGit(t, repo, "config", "core.autocrlf", "false")
	f.reviews.SetRunReviewCatalog(f.store)
	host, err := review.NewHostWithCoAuthors(ctx, f.reviews, nil, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer host.Close()
	if err := host.Load(); err != nil {
		t.Fatal(err)
	}
	// Open the run before withholding the file: startup no longer reads
	// historical proposals. The manifest must suffice after this point.
	if _, err := f.reviews.RunReview(ctx, "p", boundRun); err != nil {
		t.Fatal(err)
	}
	location, one := canonicalLocationID(repo, "workspace", "a.txt"), 1
	ref := seam.RunReviewSetRef{RunID: boundRun, SnapshotID: "snap-set", SourceSetID: "set", CatalogRevision: 1, Digest: strings.Repeat("a", 64)}
	f.store.mem.putSnapshot("p", catalogSnapshot{RunID: boundRun, SnapshotID: ref.SnapshotID, Revision: 1, UncommittedCount: &one,
		SourceSetID: ref.SourceSetID, SourceSetDigest: ref.Digest, Files: []seam.RunArtifactFile{{ArtifactID: logicalArtifactID(location, "a.txt"),
			Group: seam.RunArtifactUncommitted, LocationID: location, Repository: repo, Path: "a.txt", Sources: []seam.RunArtifactSourceRef{
				sourceRef("proposal-bound", "review_proposal", "proposal-bound", "task-bound", "attempt-bound", 1, "2026-12-26T00:00:00Z")}}}})

	var kept json.RawMessage
	if err := f.homes.Jobs.ReadSidecar(string(boundRun), jobfiles.ReviewExt, &kept); err != nil {
		t.Fatal(err)
	}
	if err := f.homes.Jobs.WriteSidecar(string(boundRun), jobfiles.ReviewExt, struct{}{}); err != nil {
		t.Fatal(err)
	}
	source, err := f.store.ResolveRunReviewSet(ctx, endpoint, ref)
	if err != nil {
		t.Fatalf("no source set without the file contents: %v", err)
	}
	if got := source.Repositories[0].Files[0].Sources[0].Digest; got != costDigest([]byte("after\n")) {
		t.Fatalf("source digest %s is not the changed file's", got)
	}
	if err := f.homes.Jobs.WriteSidecar(string(boundRun), jobfiles.ReviewExt, kept); err != nil {
		t.Fatal(err)
	}

	captured, err := host.CaptureRunReview(ctx, endpoint, seam.RunReviewCaptureCommand{CommandID: "capture", SourceSet: ref})
	if err != nil {
		t.Fatal(err)
	}
	change := captured.Proposal
	run := func(action seam.ReviewCommandAction, want seam.ReviewProposalState) {
		t.Helper()
		if _, err := host.Command(ctx, endpoint, seam.ReviewCommand{CommandID: seam.OpaqueID(action), ProposalID: change.ID,
			Revision: change.Revision, Digest: change.Digest, Action: action}); err != nil {
			t.Fatalf("%s: %v", action, err)
		}
		for deadline := time.Now().Add(time.Minute); ; time.Sleep(20 * time.Millisecond) {
			reply, err := host.Query(ctx, endpoint, seam.ReviewQuery{Action: "proposal", ProposalID: change.ID})
			if err != nil {
				t.Fatal(err)
			}
			if change = *reply.Proposal; change.State == want {
				return
			}
			if time.Now().After(deadline) {
				t.Fatalf("%s left the change %s, want %s", action, change.State, want)
			}
		}
	}
	run("approve", "landed")
	if got := costGit(t, repo, "show", "HEAD:a.txt"); got != "after" {
		t.Fatalf("landed %q", got)
	}
	run("revert", "reverted")
	if got, err := os.ReadFile(filepath.Join(repo, "a.txt")); err != nil || string(got) != "before\n" {
		t.Fatalf("after the revert a.txt holds %q: %v", got, err)
	}
}
