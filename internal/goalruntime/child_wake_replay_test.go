package goalruntime

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jeffpierce/gormlin/internal/conversation"
	"github.com/jeffpierce/gormlin/internal/filestore"
	"github.com/jeffpierce/gormlin/internal/goals"
	"github.com/jeffpierce/gormlin/internal/homes/homestest"
	"github.com/jeffpierce/gormlin/internal/jobfiles"
)

// Replays child-wake recovery against a COPY of a real goal file pair (<id>.json and <id>.history). Set
// GORMLIN_REPLAY_GOAL to the copied .json path; the test copies both files into its own temp jobs home, never
// the source. gormlin_bugs:271: goal d19ea4 held 8 wakes ("successor chain unavailable") after its move.
func TestReplayCopiedGoalChildWakesSettle(t *testing.T) {
	source := os.Getenv("GORMLIN_REPLAY_GOAL")
	if source == "" {
		t.Skip("set GORMLIN_REPLAY_GOAL to a copied goal .json (its .history beside it) to replay its child wakes")
	}
	ctx, root := context.Background(), t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "jobs"), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, from := range []string{source, strings.TrimSuffix(source, ".json") + ".history"} {
		raw, err := os.ReadFile(from)
		if err != nil {
			t.Fatal(err)
		}
		if err = os.WriteFile(filepath.Join(root, "jobs", filepath.Base(from)), raw, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	// The isolated copy is a legacy, goal-only home. Prepare it before normal open.
	files, err := filestore.New(root, nil)
	if err != nil {
		t.Fatal(err)
	}
	store, err := jobfiles.BeginRecoveryPreparation(files, nil)
	if err != nil {
		t.Fatal(err)
	}
	_, _, err = store.PrepareRecovery(ctx, func(e jobfiles.RetainedEntry) (bool, error) {
		return goals.PrepareJobRecovery(ctx, files, e.Job)
	}, func() error { return nil })
	if err = errors.Join(err, store.Close()); err != nil {
		t.Fatal(err)
	}
	h, err := homestest.Open(t, root, nil)
	if err != nil {
		t.Fatal(err)
	}
	c := conversation.NewStore(h, nil)
	if err = c.EnableTranscriptFiles(filepath.Join(root, "transcripts")); err != nil {
		t.Fatal(err)
	}
	g := goals.NewStore(h, originalTarget{}, nil)
	before, err := g.PendingChildJobWakes(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("pending child wakes before recovery: %d", len(before))
	r := New(g, nil)
	if err = r.RetryChildJobWakes(ctx, ctx, c, syntheticChildRoute); err != nil {
		t.Fatalf("recovery held wakes: %v", err)
	}
	after, err := g.PendingChildJobWakes(ctx)
	if err != nil || len(after) != 0 {
		t.Fatalf("wakes still pending after recovery: %d %v", len(after), err)
	}
	if again := r.RetryChildJobWakes(ctx, ctx, c, syntheticChildRoute); again != nil {
		t.Fatalf("second pass: %v", again)
	}
	t.Logf("pending child wakes after recovery: %d", len(after))
}
