package palace

import (
	"context"
	"fmt"
	"time"

	"github.com/jeffpierce/gormlin/internal/seam"
)

func (s *Store) Set(ctx context.Context, database string, input seam.PalaceMemory) (seam.PalaceMemory, error) {
	writer := s.writerStamp(ctx, "Set")
	s.mu.Lock()
	defer s.mu.Unlock()
	if database == "" {
		database = s.defaultDB
	}
	engine, err := s.readExistingEngineLocked(database)
	if err != nil {
		return seam.PalaceMemory{}, err
	}
	c := s.shareLocked("memory_set", database, engine)
	candidate := c.next
	now := time.Now().UTC()
	var memory Memory
	if input.ID == 0 {
		id, allocErr := allocateMemoryID(candidate)
		if allocErr != nil {
			return seam.PalaceMemory{}, allocErr
		}
		memory = Memory{ID: id, CreatedAt: now, MemoryType: input.MemoryType, Subject: input.Subject, Content: input.Content,
			Keywords: append([]string(nil), input.Keywords...), Tags: append([]string(nil), input.Tags...), Foundational: input.Foundational, IsArchived: input.Archived,
			CreatedBy: stampPtr(writer)}
	} else {
		current := candidate.Memories[input.ID]
		if current == nil {
			return seam.PalaceMemory{}, fmt.Errorf("palace: memory %d not found", input.ID)
		}
		memory = detached(*current)
		textChanged := memory.Subject != input.Subject || memory.Content != input.Content
		memory.MemoryType, memory.Subject, memory.Content = input.MemoryType, input.Subject, input.Content
		memory.Keywords, memory.Tags = append([]string(nil), input.Keywords...), append([]string(nil), input.Tags...)
		memory.Foundational, memory.IsArchived = input.Foundational, input.Archived
		if textChanged {
			memory.Vector, memory.PieceVectors = nil, nil
			memory.EmbedModel, memory.EmbedModelVersion, memory.EmbedModelDigest = "", "", ""
		}
	}
	memory.UpdatedAt, memory.UpdatedBy = now, stampPtr(writer)
	if err := s.guardAgentsWrite(writer, database, engine.Memories[memory.ID], memory); err != nil {
		return seam.PalaceMemory{}, err
	}
	if err := s.guardAgentDefUnique(writer, database, engine.Memories, engine.Memories[memory.ID], memory); err != nil {
		return seam.PalaceMemory{}, err
	}
	c.memories()[memory.ID] = &memory
	// Citation edges follow this write like a MutateMemory save
	// (citation_edges_write.go); the INFO receipt is the only record here.
	cite, citeFrame, err := s.stageCitationEdgesLocked(database, engine, candidate, memory.ID, now, writer, c.edges)
	if err != nil {
		return seam.PalaceMemory{}, err
	}
	if err := s.appendMemoryJournalLocked(database, engine, candidate, journalFrame{Action: "save", Memory: memory, CitationEdges: citeFrame}); err != nil {
		return seam.PalaceMemory{}, err
	}
	s.writerDecision("memory_set", database, "", writer)
	s.settleCitationEdgesLocked("", "set", cite, writer, now)
	return s.memoryToWire(memory), nil
}

func (s *Store) Get(_ context.Context, database string, id int64) (Memory, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if database == "" {
		database = s.defaultDB
	}
	engine, err := s.readExistingEngineLocked(database)
	if err != nil {
		return Memory{}, err
	}
	memory, ok := engine.Memories[id]
	if !ok || memory == nil {
		return Memory{}, fmt.Errorf("palace: memory %d not found", id)
	}
	return detached(*memory), nil
}

func (s *Store) Delete(ctx context.Context, database string, id int64) error {
	writer := s.writerStamp(ctx, "Delete")
	s.mu.Lock()
	defer s.mu.Unlock()
	if database == "" {
		database = s.defaultDB
	}
	engine, err := s.readExistingEngineLocked(database)
	if err != nil {
		return err
	}
	if _, ok := engine.Memories[id]; !ok || engine.Memories[id] == nil {
		return fmt.Errorf("palace: memory %d not found", id)
	}
	deleted := detached(*engine.Memories[id])
	c := s.shareLocked("memory_delete", database, engine)
	candidate := c.next
	incident := countIncidentGraphRowsBoth(candidate, id)
	var next uint64
	if incident > 0 {
		var err error
		next, err = nextGraphRevision(candidate)
		if err != nil {
			return err
		}
	}
	c.edges() // deleteMemoryEdges writes id's neighbours' buckets
	deleteMemoryEdges(candidate, id)
	if incident > 0 {
		candidate.GraphRevision = next
	}
	delete(c.memories(), id)
	cite, _, err := s.stageCitationEdgesLocked(database, engine, candidate, id, time.Now().UTC(), writer, c.edges)
	if err != nil {
		return err
	}
	if err := s.appendMemoryJournalLocked(database, engine, candidate, journalFrame{Action: "delete", Memory: deleted}); err != nil {
		return err
	}
	// This path keeps no receipt; the log line is the record of who deleted.
	s.writerDecision("memory_delete", database, "", writer)
	s.settleCitationEdgesLocked("", "delete", cite, writer, time.Now().UTC())
	return nil
}

// edgeBucketVisit, when set, sees each edge bucket deleteMemoryEdges reads
// (index "out" or "in", the bucket key). The package's tests count it to hold
// the delete to O(degree); nil in the product.
var edgeBucketVisit func(index string, bucket int64)

// deleteMemoryEdges drops memory id's buckets and every row that reaches id,
// touching only the buckets that can hold one: a row sits in OutEdges[its
// source] and InEdges[its target], so id's own InEdges name the OutEdges
// buckets to filter and its own OutEdges name the InEdges buckets. Cost is
// O(id's degree), not O(every edge in the database). A bucket left empty stays
// present, as before.
//
// Nil rows: the old full sweep also dropped nil rows from every bucket. No
// code path stores one (every append adds a non-nil row, and a gob snapshot
// cannot hold a nil slice element), so only buckets this delete touches are
// swept of them. The caller owns engine's two edge maps (engineCOW.edges).
func deleteMemoryEdges(engine *snapshotData, id int64) {
	out, in := engine.OutEdges[id], engine.InEdges[id]
	delete(engine.OutEdges, id)
	delete(engine.InEdges, id)
	sources, targets := map[int64]struct{}{}, map[int64]struct{}{}
	for _, edge := range in {
		if edge != nil && edge.SourceID != id {
			sources[edge.SourceID] = struct{}{}
		}
	}
	for _, edge := range out {
		if edge != nil && edge.TargetID != id {
			targets[edge.TargetID] = struct{}{}
		}
	}
	for source := range sources {
		filterBucket(engine.OutEdges, "out", source, id, false)
	}
	for target := range targets {
		filterBucket(engine.InEdges, "in", target, id, true)
	}
}

// filterBucket rewrites index[bucket] without the rows that reach id; an
// absent bucket stays absent.
func filterBucket(index map[int64][]*Edge, name string, bucket, id int64, target bool) {
	edges, ok := index[bucket]
	if !ok {
		return
	}
	if edgeBucketVisit != nil {
		edgeBucketVisit(name, bucket)
	}
	index[bucket] = filterEdges(edges, id, target)
}

// filterEdges returns edges without nil rows and the rows that reach id. It
// never writes into edges, which may be a published engine's (copy-on-write):
// an unchanged slice is returned as it is, a changed one is a new slice.
func filterEdges(edges []*Edge, id int64, target bool) []*Edge {
	var out []*Edge
	for i, edge := range edges {
		if edge == nil || (target && edge.SourceID == id) || (!target && edge.TargetID == id) {
			if out == nil {
				out = append(make([]*Edge, 0, len(edges)-1), edges[:i]...)
			}
			continue
		}
		if out != nil {
			out = append(out, edge)
		}
	}
	if out == nil {
		return edges
	}
	return out
}

func (s *Store) SetDefault(_ context.Context, database string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.catalog[database]; !ok {
		return fmt.Errorf("palace: database %q not found", database)
	}
	s.defaultDB = database
	return s.saveCatalogLocked()
}
