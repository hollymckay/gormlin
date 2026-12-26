package palace

// similarity_projection_test.go — targeted regression support for the
// similarity leaf's Gormlin-native Rebuild/Stamp/Footprint/Discard and the
// SimilarityService freshness handling, against a real Store fixture (the
// pattern in projection_seam_test.go: Open a temporary store, mutate memories
// through it, AcquireView). It is not the witness; that runs against the real operator surface with a live
// embedder. Vectors are written directly onto the snapshot the same way
// semantic_embed.go's EmbedMemory persists one (cloneSnapshot, detached,
// saveSnapshotLocked), so these cases exercise the real disk-backed View
// without a live Ollama endpoint — a SimilarityCohortReader is injected with
// the exact cohort those vectors were stamped under, standing in for the
// pinned embedding profile capture.

import (
	"context"

	"testing"

	"github.com/jeffpierce/gormlin/internal/seam"
)

// similarityTestSaveMemory creates one memory through the ordinary mutation
// path, matching every other Palace regression test's fixture setup.
func similarityTestSaveMemory(t *testing.T, store *Store, database, commandID, subject string) int64 {
	t.Helper()
	receipt, err := store.MutateMemory(context.Background(), seam.PalaceMemoryMutation{
		CommandID: commandID, Database: database, Action: "save",
		Memory: seam.PalaceMemory{MemoryType: "note", Subject: subject, Content: subject + " content"},
	})
	if err != nil {
		t.Fatalf("save memory %s: %v", commandID, err)
	}
	return receipt.Memory.ID
}
