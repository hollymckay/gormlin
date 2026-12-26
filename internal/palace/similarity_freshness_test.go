package palace

// similarity_freshness_test.go — the regression for the freshness comparison on
// the similarity projection, which is the PREREQUISITE for making
// `palace.similarity` live: similarity_service.go's `ensureFreshness` must
// discard on `Cohort`/`ConfigRevision` change, comparing
// BuiltUnder.ConfigRevision, or a policy edit would serve as fresh.
//
// Gormlin-native; nothing ported. The earlier implementation keyed its similarity index on a revision
// counter it bumped on write and had no configuration revision or cohort at all.
//
// THE FAILURE BEING PROTECTED is a wrong answer, not a crash: without this comparison
// a stamped neighbors read after a threshold edit returns the OLD admission set, and
// the reply's own Policy and ConfigRevision fields name the NEW revision it was not
// built under, so a consumer reading the reply has no way to know. That is why these
// tests assert the served STATE and not just that Discard was called.

import (
	"context"
	"log/slog"
	"testing"

	"github.com/jeffpierce/gormlin/internal/seam"
)

// freshnessFixture is a real Store with two embedded memories and a similarity
// service whose policy and cohort readers are controllable, so a "live edit" in these
// tests is the same thing it is in production: the reader answering differently on the
// next read.
type freshnessFixture struct {
	store    *Store
	service  *SimilarityService
	policy   SimilarityPolicy
	revision uint64
	cohort   VectorCohort
}

func newFreshnessFixture(t *testing.T) *freshnessFixture {
	t.Helper()
	ctx := context.Background()
	store, err := Open(ctx, t.TempDir(), "main", slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })

	f := &freshnessFixture{store: store, policy: DefaultSimilarityPolicy(), revision: 4,
		cohort: VectorCohort{Model: "qwen3", InputScheme: "subject+content", ModelDigest: "sha256:aa", Dimensions: 4}}
	for i, subject := range []string{"alpha", "beta"} {
		if _, err := store.MutateMemory(ctx, seam.PalaceMemoryMutation{
			CommandID: string(rune('a' + i)), Database: "main", Action: "save",
			Memory: seam.PalaceMemory{MemoryType: "note", Subject: subject, Content: "shared body text"},
		}); err != nil {
			t.Fatal(err)
		}
	}
	projection := NewSimilarityProjection(store,
		func(context.Context) (SimilarityPolicy, uint64, error) { return f.policy, f.revision, nil },
		func(context.Context) (VectorCohort, error) { return f.cohort, nil },
		nil)
	f.service = NewSimilarityService(store, projection)
	return f
}

// build forces one rebuild at the current policy and cohort, then reports the state
// the projection published.
func (f *freshnessFixture) build(t *testing.T) {
	t.Helper()
	view, err := f.store.AcquireView(context.Background(), "main")
	if err != nil {
		t.Fatal(err)
	}
	defer view.Release()
	if err := f.service.projection.Rebuild(context.Background(), view); err != nil {
		t.Fatal(err)
	}
	if _, state, _ := f.service.projection.Stamp("main"); state != ProjectionReady {
		t.Fatalf("the fixture did not build: state %q", state)
	}
}

// stampedState is what a STAMPED read reports. Stamped is the interesting freshness:
// it is the one that may serve a built answer, so it is the one a missed discard would
// serve a wrong answer through.
func (f *freshnessFixture) stampedState(t *testing.T) string {
	t.Helper()
	reply, err := f.service.SimilarityStats(context.Background(),
		seam.PalaceSimilarityStatsRequest{Database: "main"})
	if err != nil {
		t.Fatalf("a stamped stats read refused: %v", err)
	}
	return reply.State
}

// A REVISION bump with the same four knob values is STALENESS, not a discard
// (Option C, Jeff 2026-12-01: a full rebuild only on a threshold/top-K/model/
// cohort change). A stamped read says "stale" and still names the revision the
// state was built at, so it never claims the new one; a current read restamps the
// state at the new revision with no full rebuild (built_at is unchanged).
func TestAConfigRevisionBumpAloneIsStaleThenRestamped(t *testing.T) {
	f := newFreshnessFixture(t)
	f.build(t)
	ctx := context.Background()
	before, err := f.service.SimilarityStats(ctx, seam.PalaceSimilarityStatsRequest{Database: "main"})
	if err != nil {
		t.Fatal(err)
	}
	f.revision = 9
	stamped, err := f.service.SimilarityStats(ctx, seam.PalaceSimilarityStatsRequest{Database: "main"})
	if err != nil {
		t.Fatal(err)
	}
	if stamped.State != string(ProjectionStale) || stamped.ConfigRevision != 4 {
		t.Fatalf("after a revision bump a stamped read = %q at revision %d, want stale at 4", stamped.State, stamped.ConfigRevision)
	}
	current, err := f.service.SimilarityStats(ctx, seam.PalaceSimilarityStatsRequest{Database: "main",
		Freshness: seam.PalaceSimilarityFreshnessCurrent})
	if err != nil {
		t.Fatal(err)
	}
	if current.State != string(ProjectionReady) || current.ConfigRevision != 9 || current.BuiltAt != before.BuiltAt {
		t.Fatalf("current read after a revision bump = %q rev %d built_at %q, want ready rev 9 built_at %q (no full rebuild)",
			current.State, current.ConfigRevision, current.BuiltAt, before.BuiltAt)
	}
}
