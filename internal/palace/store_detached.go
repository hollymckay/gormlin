package palace

// store_detached.go - memory copy and wire helpers, split out of store.go at a
// function boundary for the 300-line file limit.

import (
	"time"

	"github.com/jeffpierce/gormlin/internal/seam"
)

func detached(memory Memory) Memory {
	memory.Project = append([]string(nil), memory.Project...)
	memory.Keywords = append([]string(nil), memory.Keywords...)
	memory.Tags = append([]string(nil), memory.Tags...)
	memory.Vector = append([]float32(nil), memory.Vector...)
	if memory.PieceVectors != nil {
		pieces := make([][]float32, len(memory.PieceVectors))
		for i, v := range memory.PieceVectors {
			pieces[i] = append([]float32(nil), v...)
		}
		memory.PieceVectors = pieces
	}
	memory.AllowedInstances = append([]string(nil), memory.AllowedInstances...)
	if memory.CreatedBy != nil {
		writer := *memory.CreatedBy
		memory.CreatedBy = &writer
	}
	if memory.UpdatedBy != nil {
		writer := *memory.UpdatedBy
		memory.UpdatedBy = &writer
	}
	if memory.ExpiresAt != nil {
		value := *memory.ExpiresAt
		memory.ExpiresAt = &value
	}
	return memory
}

func (s *Store) memoryToWire(memory Memory) seam.PalaceMemory {
	return seam.PalaceMemory{WrittenBy: s.writtenBy(memoryWriter(memory)), ID: memory.ID, CreatedAt: memory.CreatedAt.UTC().Format(time.RFC3339Nano), UpdatedAt: memory.UpdatedAt.UTC().Format(time.RFC3339Nano), MemoryType: memory.MemoryType, Subject: memory.Subject, Content: memory.Content, Keywords: append([]string(nil), memory.Keywords...), Tags: append([]string(nil), memory.Tags...), Foundational: memory.Foundational, Archived: memory.IsArchived}
}
