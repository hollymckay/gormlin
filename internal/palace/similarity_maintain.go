package palace

// similarity_maintain.go — Gormlin-native. Upkeep proportional to change
// (gormlin_bugs:580, jeff:227 option C): finding what a write changed costs
// one pointer comparison per memory, and a write that changed no vector,
// archive flag or exclusion does no similarity work at all. Published engines
// are immutable and share every unchanged *Memory (engine_published.go), so
// a memory whose pointer is the one the state was built from cannot have
// changed. Only a memory whose pointer moved is looked at, and only one whose
// eligibility or vector bytes moved is "changed". A View that is not the
// Store's own (test fakes, wrapped views) is diffed by content instead.

import (
	"context"
	"math"
	"sort"
)

// similarityDiff is what moved between a maintained corpus and a View.
type similarityDiff struct {
	changed       []int64           // ascending; eligibility or vector changed
	next          *similarityCorpus // the corpus at the View (prior when nothing eligible changed)
	members       map[int64]*Memory // identity updates applied after publish (nil = gone)
	excluded      map[int64]bool    // the View's exclusion set
	graphRevision uint64
	walked        int
	method        string // "identity" or "content"
}

func similarityDiffAt(ctx context.Context, view View, cohort VectorCohort, prior *similarityCorpus) (*similarityDiff, error) {
	memories, isStore := similarityStoreMemories(view)
	if !isStore || prior.members == nil {
		return similarityDiffContent(ctx, view, cohort, prior)
	}
	d := &similarityDiff{excluded: prior.excludedIDs, graphRevision: view.Generation().GraphRevision, method: "identity",
		members: map[int64]*Memory{}}
	candidates := map[int64]bool{}
	if d.graphRevision != prior.graphRevision {
		excluded, err := similarityExcludedNow(ctx, view)
		if err != nil {
			return nil, err
		}
		for id := range excluded {
			if !prior.excludedIDs[id] {
				candidates[id] = true
			}
		}
		for id := range prior.excludedIDs {
			if !excluded[id] {
				candidates[id] = true
			}
		}
		d.excluded = excluded
	}
	seen := 0
	for id, m := range memories {
		if m == nil || m.ID != id {
			continue
		}
		d.walked++
		if old, ok := prior.members[id]; ok {
			seen++
			if old == m {
				continue
			}
		}
		candidates[id], d.members[id] = true, m
	}
	if seen < len(prior.members) {
		for id := range prior.members {
			if m := memories[id]; m == nil || m.ID != id {
				candidates[id], d.members[id] = true, nil
			}
		}
	}
	for id := range candidates {
		m := memories[id]
		if m != nil && m.ID != id {
			m = nil
		}
		vector, eligible := similarityEligibleVector(m, cohort, d.excluded[id])
		i, was := prior.index[id]
		if eligible != was || (eligible && !similaritySameVector(prior.vectors[i], vector)) {
			d.changed = append(d.changed, id)
		}
	}
	sort.Slice(d.changed, func(i, j int) bool { return d.changed[i] < d.changed[j] })
	d.next = prior
	if len(d.changed) > 0 {
		next, err := prior.withChanges(ctx, d.changed, func(id int64) ([]float32, bool) {
			m := memories[id]
			if m != nil && m.ID != id {
				m = nil
			}
			return similarityEligibleVector(m, cohort, d.excluded[id])
		})
		if err != nil {
			return nil, err
		}
		d.next = next
	}
	return d, memoryContext(ctx)
}

// similarityDiffContent diffs a View that is not the Store's own by building
// its corpus and comparing vector bytes.
func similarityDiffContent(ctx context.Context, view View, cohort VectorCohort, prior *similarityCorpus) (*similarityDiff, error) {
	fresh, err := newSimilarityCorpus(ctx, view, cohort, false)
	if err != nil {
		return nil, err
	}
	fresh.cohort, fresh.graphRevision = cohort, view.Generation().GraphRevision
	d := &similarityDiff{next: fresh, excluded: fresh.excludedIDs, graphRevision: fresh.graphRevision, walked: len(fresh.ids), method: "content"}
	for id, i := range fresh.index {
		if j, ok := prior.index[id]; !ok || !similaritySameVector(prior.vectors[j], fresh.vectors[i]) {
			d.changed = append(d.changed, id)
		}
	}
	for id := range prior.index {
		if _, ok := fresh.index[id]; !ok {
			d.changed = append(d.changed, id)
		}
	}
	sort.Slice(d.changed, func(i, j int) bool { return d.changed[i] < d.changed[j] })
	if len(d.changed) == 0 {
		d.next = prior
	}
	return d, nil
}

// apply records the View's identity on the corpus that is now published. It
// runs under the rebuild gate, after the publish succeeded.
func (d *similarityDiff) apply() {
	c := d.next
	if c.members != nil {
		for id, m := range d.members {
			if m == nil {
				delete(c.members, id)
			} else {
				c.members[id] = m
			}
		}
	}
	c.excludedIDs, c.graphRevision = d.excluded, d.graphRevision
}

// similarityEligibleVector is newSimilarityCorpus's eligibility rule for one
// memory: live, not excluded, a usable vector in the cohort.
func similarityEligibleVector(m *Memory, cohort VectorCohort, excluded bool) ([]float32, bool) {
	if m == nil || m.IsArchived || excluded || !memoryVectorsComplete(*m) || !sameVectorCohort(storedVectorCohort(*m), cohort) {
		return nil, false
	}
	return m.Vector, true
}

// similaritySameVector compares bits; the same backing array is equal at once.
func similaritySameVector(a, b []float32) bool {
	if len(a) != len(b) {
		return false
	}
	if len(a) == 0 || &a[0] == &b[0] {
		return true
	}
	for k := range a {
		if math.Float32bits(a[k]) != math.Float32bits(b[k]) {
			return false
		}
	}
	return true
}

// similarityExcludedNow is similarityAuthorityExcluded without EachEdge's
// whole-graph sort when the View is the Store's own (a set needs no order).
func similarityExcludedNow(ctx context.Context, view View) (map[int64]bool, error) {
	v, ok := view.(*storeView)
	if !ok {
		return similarityAuthorityExcluded(ctx, view)
	}
	v.mu.Lock()
	snap, released := v.snap, v.released
	v.mu.Unlock()
	if released || snap == nil {
		return nil, v.releasedError()
	}
	excluded := make(map[int64]bool)
	for _, edges := range snap.OutEdges {
		for _, edge := range edges {
			if edge == nil || edge.Class != EdgeClassSemantic {
				continue
			}
			definition, err := LookupRelationType(edge.RelationType)
			if err == nil && definition.Status == RelationStatusActive && definition.Classification == RelationClassificationExclusionary {
				excluded[edge.TargetID] = true
			}
		}
	}
	return excluded, memoryContext(ctx)
}

// withChanges is c with every changed id dropped and, when eligible now,
// re-added with its current vector; ids stay ascending. O(n) copy.
func (c *similarityCorpus) withChanges(ctx context.Context, changed []int64, vectorOf func(int64) ([]float32, bool)) (*similarityCorpus, error) {
	next := &similarityCorpus{cohort: c.cohort, members: c.members, excludedIDs: c.excludedIDs, graphRevision: c.graphRevision,
		ids: make([]int64, 0, len(c.ids)+len(changed)), vectors: make([][]float32, 0, len(c.ids)+len(changed)),
		norms: make([]float64, 0, len(c.ids)+len(changed))}
	add := func(id int64, vector []float32, norm float64) {
		next.ids, next.vectors, next.norms = append(next.ids, id), append(next.vectors, vector), append(next.norms, norm)
	}
	addChanged := func(id int64) error {
		vector, ok := vectorOf(id)
		if !ok {
			return nil
		}
		norm, err := similarityScanNorm(ctx, vector)
		if err == nil {
			add(id, vector, norm)
		}
		return err
	}
	at := 0
	for i, id := range c.ids {
		for ; at < len(changed) && changed[at] < id; at++ {
			if err := addChanged(changed[at]); err != nil {
				return nil, err
			}
		}
		if at < len(changed) && changed[at] == id {
			if err := addChanged(id); err != nil {
				return nil, err
			}
			at++
			continue
		}
		add(id, c.vectors[i], c.norms[i])
	}
	for ; at < len(changed); at++ {
		if err := addChanged(changed[at]); err != nil {
			return nil, err
		}
	}
	sameIDs := len(next.ids) == len(c.ids)
	for i := 0; sameIDs && i < len(c.ids); i++ {
		sameIDs = next.ids[i] == c.ids[i]
	}
	if sameIDs {
		next.index = c.index
	} else {
		next.index = make(map[int64]int, len(next.ids))
		for i, id := range next.ids {
			next.index[id] = i
		}
	}
	return next, nil
}
