// ported from the earlier implementation
// ported 2026-09-21
// seam adaptation: BuildGraphContext becomes a free function over one View
// instead of an *Engine method taking e.mu.RLock; view.Memory/OutEdges/
// InEdges replace the locked memories/outEdges/inEdges maps, and the View's
// own borrowed []Edge slices replace *Edge pointer walks. The earlier implementation's
// semanticClaimAdjacency (citation_isolation.go, owned elsewhere per the
// ownership note for similarity and graph-query) is not ported here: the
// context walk reads every stored class ("no edges means no graph"), and the
// node summary's connection count and type list now include citation rows
// too; only similarity rows, projected from vectors, stay out of both
// [bug:725]. GraphContext and GraphEdge are declared here rather
// than in types.go: the earlier code has them in types.go, but that file is one of the
// Store owner's shared files, so they are declared in the
// one file that produces them instead.
// The breadth-first walk orders each frontier and its eligible neighbors by
// memory ID before applying the node cap; rendering uses the same stable order.
package palace

import (
	"context"
	"slices"

	"github.com/jeffpierce/gormlin/internal/seam"
)

const maxGraphNodes = 30

// GraphContext is the BFS-expanded neighborhood around a set of seed
// memories, built by BuildGraphContext.
type GraphContext struct {
	Nodes map[int64]string
	// Archived records the snapshot's archive state for every rendered node.
	Archived   map[int64]bool
	Edges      []GraphEdge
	SeedIDs    []int64
	TotalEdges int
	// Truncated reports whether the BFS was cut short by the node cap, exact
	// at every depth: it is true when an eligible neighbor is rejected by
	// the node cap, and never for an ordinary depth-limit stop. Use this field, not
	// OmittedNodes, to answer "was the result complete."
	Truncated bool
	// OmittedNodes counts the distinct eligible neighbours the cap rejected.
	// Every admitted node at an expandable depth is examined, so it is
	// nonzero exactly when Truncated is true, and exact when the cut falls
	// on the last level walked. An omitted node is not expanded, so at
	// depth >= 2 its own neighbours further out are not counted and the
	// value is then a lower bound. See graph_context_test.go for the
	// measured cases.
	OmittedNodes int
	// NodeOrder is the ascending memory-id order the render pass actually
	// walked, published so the order is observable and not merely asserted
	// It holds exactly the keys of Nodes, ascending. It is empty
	// when no node was rendered.
	NodeOrder []int64
	// ClassCounts counts the collected edges per class name; derived similar
	// edges are counted under "derived_similarity". DerivedEdges is that count.
	ClassCounts  map[string]int
	DerivedEdges int
	// SimilarityState is "ready" when derived similar edges were traversed,
	// otherwise the cause they were not (empty when none were asked for), or
	// "vector_pending" when a live seed has no usable vector yet
	// (PendingSeeds names them).
	SimilarityState string
	PendingSeeds    []int64
	// SimilarityBuild is the typed degraded state while the similarity
	// projection is built off the caller's path (similarity_async.go).
	SimilarityBuild *seam.PalaceSimilarityDegradation
	// SkippedArchived counts edges left out because their far end is archived
	// and the caller walked active memories only (recall archive=active).
	SkippedArchived int
}

type GraphEdge struct {
	Source   int64
	Target   int64
	Type     string
	Strength float64
	Class    EdgeClass
	Derived  bool
}

// BuildGraphContext is a pure stage over one View: it reads Memory and edge
// rows, computes with no lock held (the View already borrowed its state with
// no lock), and returns a detached GraphContext. mode is "summary" (default)
// or "full". Every stored class participates (Jeff 2026-12-01 11:39 PT, "no
// edges means no graph"); BuildGraphContextDerived adds the similarity
// projection's derived "similar" edges. A cancelled context propagates its
// own error and returns no partial GraphContext.
func BuildGraphContext(ctx context.Context, view View, seedIDs []int64, depth int, mode string) (*GraphContext, error) {
	return BuildGraphContextDerived(ctx, view, seedIDs, depth, mode, nil)
}

// BuildGraphContextDerived is BuildGraphContext with derived similar edges.
func BuildGraphContextDerived(ctx context.Context, view View, seedIDs []int64, depth int, mode string, derived *similarityDerived) (*GraphContext, error) {
	return BuildGraphContextScoped(ctx, view, seedIDs, depth, mode, derived, false)
}

// BuildGraphContextScoped is BuildGraphContextDerived that, with activeOnly,
// never admits an archived memory as a node or edge end (recall archive=active).
func BuildGraphContextScoped(ctx context.Context, view View, seedIDs []int64, depth int, mode string, derived *similarityDerived, activeOnly bool) (*GraphContext, error) {
	if err := memoryContext(ctx); err != nil {
		return nil, err
	}
	if depth <= 0 {
		depth = 1
	}
	if mode == "" {
		mode = "summary"
	}

	seeds := append([]int64(nil), seedIDs...)
	slices.Sort(seeds)
	gctx := &GraphContext{Nodes: make(map[int64]string), Archived: make(map[int64]bool), SeedIDs: seeds}
	cap := maxGraphNodes + len(seedIDs)
	visited, edges, omitted, skipped, err := walkGraphContext(ctx, view, seeds, depth, cap, derived, activeOnly)
	if err != nil {
		return nil, err
	}
	gctx.SkippedArchived = skipped
	gctx.Truncated = len(omitted) > 0
	gctx.OmittedNodes = len(omitted)

	// Render in the same deterministic memory-ID order as selection.
	renderOrder := make([]int64, 0, len(visited))
	for id := range visited {
		renderOrder = append(renderOrder, id)
	}
	slices.Sort(renderOrder)

	nodeCount := 0
	for _, id := range renderOrder {
		if err := memoryContext(ctx); err != nil {
			return nil, err
		}
		if nodeCount >= cap {
			gctx.OmittedNodes++
			continue
		}
		mem, exists := view.Memory(id)
		if !exists {
			continue
		}
		if mode == "summary" {
			gctx.Nodes[id] = graphContextNodeSummary(view, mem)
		} else {
			subj := mem.Subject
			if subj == "" {
				subj = truncateGraphContextStr(mem.Content, 60)
			}
			gctx.Nodes[id] = subj
		}
		gctx.Archived[id] = mem.IsArchived
		gctx.NodeOrder = append(gctx.NodeOrder, id)
		nodeCount++
	}

	if mode == "full" {
		gctx.Edges = edges
	}
	gctx.TotalEdges = len(edges)
	gctx.ClassCounts, gctx.DerivedEdges = graphEdgeClassCounts(edges)
	if derived != nil {
		gctx.SimilarityState, gctx.PendingSeeds = derived.seedState(ctx, view, seeds)
		gctx.SimilarityBuild = derived.build
	}
	if err := memoryContext(ctx); err != nil {
		return nil, err
	}
	return gctx, nil
}
