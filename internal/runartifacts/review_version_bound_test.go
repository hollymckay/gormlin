package runartifacts

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/jeffpierce/gormlin/internal/config"
	"github.com/jeffpierce/gormlin/internal/conversation"
	"github.com/jeffpierce/gormlin/internal/dag"
	"github.com/jeffpierce/gormlin/internal/homes"
	"github.com/jeffpierce/gormlin/internal/jobfiles"
	"github.com/jeffpierce/gormlin/internal/objects"
	"github.com/jeffpierce/gormlin/internal/review"
	"github.com/jeffpierce/gormlin/internal/seam"
)

const boundRun seam.OpaqueID = "bound-run"

// boundFixture is a run whose review file holds one proposal made by the real
// Git capture and written by the real sidecar writer, and a run artifact
// store that reads it through the review book.
type boundFixture struct {
	store   *Store
	stored  review.Snapshot
	homes   *homes.Homes
	reviews *review.Store
}

func newBoundFixture(t *testing.T, path string, before, after []byte) *boundFixture {
	t.Helper()
	ctx := context.Background()
	root := t.TempDir()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	h, err := homes.Open(filepath.Join(root, "data"), log)
	if err != nil {
		t.Fatal(err)
	}
	repo := filepath.Join(root, "repo")
	if err := os.MkdirAll(repo, 0o755); err != nil {
		t.Fatal(err)
	}
	costGit(t, repo, "init", "-q")
	if err := os.WriteFile(filepath.Join(repo, path), before, 0o644); err != nil {
		t.Fatal(err)
	}
	costGit(t, repo, "add", "-A")
	costGit(t, repo, "commit", "-q", "-m", "base")
	if err := os.WriteFile(filepath.Join(repo, path), after, 0o644); err != nil {
		t.Fatal(err)
	}
	snapshot, err := review.Capture(ctx, repo, []string{path})
	if err != nil {
		t.Fatalf("capture refused the change: %v", err)
	}
	created := time.Now().UTC().Add(-time.Hour)
	body, _ := json.Marshal(map[string]any{"run_id": boundRun, "principal": "p", "state": "running", "revision": 1,
		"created_at": created.Format(time.RFC3339Nano), "title": "bound fixture",
		"parent":         seam.ConversationCoordinate{ConversationID: "chat", StandingAgentID: "agent", HeadID: "head", Generation: 1},
		"parent_binding": map[string]any{"binding": seam.WorkBindingIntent{ModelBindingID: "binding"}}})
	if err := h.Jobs.Write(jobfiles.Job{ID: string(boundRun), Kind: "dag", State: jobfiles.StateRunning, CreatedAt: created, Body: body,
		Owner: jobfiles.Owner{ConversationID: "chat", StandingAgentID: "agent"}}); err != nil {
		t.Fatal(err)
	}
	file := struct {
		Proposals []costProposalRow `json:"proposals"`
		Actions   []costActionRow   `json:"actions"`
	}{Proposals: []costProposalRow{{Seq: 1, Principal: "p", OriginKind: "worker_proposal", Proposal: review.Proposal{
		ID: "proposal-bound", RunID: boundRun, TaskID: "task-bound", AttemptID: "attempt-bound", Intent: "blank lines",
		State: "proposed", Revision: 1, CreatedAt: created, Snapshot: snapshot}}}, Actions: []costActionRow{}}
	if err := h.Jobs.WriteSidecar(string(boundRun), jobfiles.ReviewExt, file); err != nil {
		t.Fatalf("sidecar writer refused the proposal: %v", err)
	}
	objectStore := objects.Store{Root: filepath.Join(root, "objects")}
	runs, err := dag.NewStore(dag.StoreConfig{Homes: h, Conversations: conversation.NewStore(h, log), Configuration: config.NewAuthority(config.Config{}, log), Objects: &objectStore, Logger: log})
	if err != nil {
		t.Fatal(err)
	}
	reviews := review.NewStore(h, runs, log)
	store := NewStore(h, objectStore, nil, nil, nil, log)
	store.SetRunSources(OwnedRunSources{Runs: runs, Reviews: reviews, Log: log})
	store.mem.putSnapshot("p", catalogSnapshot{RunID: boundRun, SnapshotID: "snap-bound"})
	return &boundFixture{store: store, stored: snapshot, homes: h, reviews: reviews}
}

// open asks for the version the way the catalog lists it: the location is
// keyed by the repository capture recorded, which on Windows is Git's long
// path, not the short temp path the fixture made the repository at.
func (f *boundFixture) open(path string) (objects.Ref, error) {
	action := &seam.RunArtifactAction{Kind: "open", SourceID: "proposal-bound", ProposalID: "proposal-bound", Revision: 1,
		Digest: f.stored.Digest, Path: path, LocationID: canonicalLocationID(f.stored.Repository, "workspace", path)}
	return f.store.reviewVersionObject(context.Background(), "snap-bound", action)
}

// gormlin_bugs:640 (Dot's repro): 1.5 MiB of blank lines is well inside the
// capture bound (raw images), but every blank line becomes a diff row, so the
// whole proposal document is far larger than the raw bytes. Capture and the
// sidecar writer keep it; opening the retained version must give back the
// exact bytes, not refuse a proposal that was accepted.
func TestRetainedProposalCaptureAcceptsOpens(t *testing.T) {
	if testing.Short() {
		t.Skip("writes and reads a proposal of about 70 MiB")
	}
	after := bytes.Repeat([]byte("\n"), 3<<19) // 1.5 MiB of blank lines
	f := newBoundFixture(t, "blank.txt", []byte("start\n"), after)

	whole, err := json.Marshal(review.Proposal{Snapshot: f.stored})
	if err != nil {
		t.Fatal(err)
	}
	if len(whole) <= maxRetainedProposalBytes {
		t.Fatalf("fixture no longer reproduces: whole proposal is %d bytes, open bound %d", len(whole), maxRetainedProposalBytes)
	}

	ref, err := f.open("blank.txt")
	if err != nil {
		t.Fatalf("captured and retained proposal refused on open: %v", err)
	}
	if ref.Size != int64(len(after)) || ref.Digest != costDigest(after) {
		t.Fatalf("opened %d bytes digest %s, want the retained %d bytes digest %s", ref.Size, ref.Digest, len(after), costDigest(after))
	}
}
