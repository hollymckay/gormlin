// ported from the earlier implementation
// ported 2026-09-21
// seam adaptation: the earlier test built fixtures directly against a locked
// *Engine (NewNamed, e.Set, e.Link) and called e.BuildGraphContext. This
// port builds fixtures through the real Store command surface — Open,
// MutateMemory, MutateGraph — the seam's fresh-temporary-store fixture
// — then AcquireView and calls the free-function
// BuildGraphContext(ctx, view, ...).
// divergences: the walk selects one whole level at a time in ascending memory
// ID and expands every admitted node at an expandable depth, so the two
// depth-2 cases below count every node the cap cut; their numbers are
// derived for that walk. The depth-1 case is unchanged.
package palace

import (
	"context"
	"fmt"
	"log/slog"
	"testing"

	"github.com/jeffpierce/gormlin/internal/seam"
)

// graphContextFixture is a small Store-backed builder so each test can
// describe its graph as parent/child pairs without repeating the
// MutateMemory/MutateGraph ceremony. It is local to this file only.
type graphContextFixture struct {
	t        *testing.T
	ctx      context.Context
	store    *Store
	revision uint64
	seq      int
}

func newGraphContextFixture(t *testing.T) *graphContextFixture {
	t.Helper()
	ctx := context.Background()
	store, err := Open(ctx, t.TempDir(), "main", slog.Default())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	closeOnCleanup(t, store)
	return &graphContextFixture{t: t, ctx: ctx, store: store}
}

func (f *graphContextFixture) nextCommandID() string {
	f.seq++
	return fmt.Sprintf("graph-context-fixture-%d", f.seq)
}

func (f *graphContextFixture) memory(subject string) int64 {
	f.t.Helper()
	receipt, err := f.store.MutateMemory(f.ctx, seam.PalaceMemoryMutation{
		CommandID: f.nextCommandID(),
		Database:  "main",
		Action:    "save",
		Memory:    seam.PalaceMemory{MemoryType: "note", Subject: subject, Content: subject},
	})
	if err != nil {
		f.t.Fatalf("MutateMemory(%s): %v", subject, err)
	}
	return receipt.Memory.ID
}

func (f *graphContextFixture) link(source, target int64) {
	f.t.Helper()
	strength := 1.0
	receipt, err := f.store.MutateGraph(f.ctx, seam.PalaceGraphMutation{
		CommandID:    f.nextCommandID(),
		Database:     "main",
		Action:       "link",
		SourceID:     source,
		TargetID:     target,
		RelationType: RelationRelatesTo,
		Strength:     &strength,
	})
	if err != nil {
		f.t.Fatalf("MutateGraph(%d->%d): %v", source, target, err)
	}
	f.revision = receipt.GraphRevision
}

func (f *graphContextFixture) view() View {
	f.t.Helper()
	view, err := f.store.AcquireView(f.ctx, "main")
	if err != nil {
		f.t.Fatalf("AcquireView: %v", err)
	}
	return view
}

// TestBuildGraphContext_OmittedNodesCountsCapDrops is task #40 Part B's
// regression test, ported. ctx.OmittedNodes used to be structurally
// unreachable: the BFS gates every addition to `visited` on
// `len(visited) < cap` (see graph_context.go), so `visited` can never exceed
// cap, and the render loop's `nodeCount >= cap` guard — which looks at a map
// that can never be over-cap — therefore never fires. This test builds a hub
// with more direct neighbours than maxGraphNodes(30) allows through a single
// seed's budget, and asserts the counter comes back nonzero.
func TestBuildGraphContext_OmittedNodesCountsCapDrops(t *testing.T) {
	f := newGraphContextFixture(t)

	hubID := f.memory("hub")

	const numChildren = 40 // > maxGraphNodes(30), so some children must be dropped
	for i := 0; i < numChildren; i++ {
		childID := f.memory("child")
		f.link(hubID, childID)
	}

	view := f.view()
	defer view.Release()
	gctx, err := BuildGraphContext(context.Background(), view, []int64{hubID}, 1, "summary")
	if err != nil {
		t.Fatalf("BuildGraphContext: %v", err)
	}
	if gctx == nil {
		t.Fatal("expected non-nil GraphContext")
	}

	// cap = maxGraphNodes + len(seedIDs) = 30 + 1 = 31: the hub plus 30 of
	// its 40 children fit in the budget, so exactly 10 children must be
	// reported as omitted.
	const wantOmitted = numChildren - maxGraphNodes
	if gctx.OmittedNodes != wantOmitted {
		t.Errorf("OmittedNodes = %d, want %d (numChildren=%d, maxGraphNodes=%d)",
			gctx.OmittedNodes, wantOmitted, numChildren, maxGraphNodes)
	}
	if gctx.OmittedNodes <= 0 {
		t.Fatal("OmittedNodes must be > 0 when the BFS cap actually drops nodes — this is the whole point of the regression test")
	}
	if !gctx.Truncated {
		t.Error("Truncated = false despite the cap dropping 10 children, want true")
	}
}
