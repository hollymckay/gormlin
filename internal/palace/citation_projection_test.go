package palace

// citation_projection_test.go — Gormlin-native integration coverage for the seam
// itself, replacing the earlier DBManager-scoped citation_rebuild_test.go,
// citation_reconcile_local_test.go, citation_reconcile_cross_test.go and
// dbmanager_citations_test.go, none of which port (they exercise
// DBManager/Engine plumbing this seam does not have). This exercises the real
// path a caller takes: Open a temporary Store, save memories that cite each
// other across catalogued databases, then read through
// seam.PalaceCitationsService exactly as a tool or the Admin surface would —
// proving the resolved/dangling/out-of-scope split, the local and cross
// drift, and the stale-then-rebuild transition against real Generations
// rather than mocks.

import (
	"context"

	"testing"

	"github.com/jeffpierce/gormlin/internal/seam"
)

func citationCreateDatabase(t *testing.T, store *Store, name string) {
	t.Helper()
	store.mu.Lock()
	err := store.createLocked(name, "test database")
	store.mu.Unlock()
	if err != nil {
		t.Fatalf("createLocked(%q): %v", name, err)
	}
}

func citationSaveMemory(t *testing.T, ctx context.Context, store *Store, commandID, database string, id int64, expected, subject, content string) seam.PalaceMemoryReceipt {
	t.Helper()
	receipt, err := store.MutateMemory(ctx, seam.PalaceMemoryMutation{
		CommandID: commandID, Database: database, Action: "save", Memory: seam.PalaceMemory{ID: id, MemoryType: "note", Subject: subject, Content: content},
	})
	if err != nil {
		t.Fatalf("MutateMemory(%s:%d): %v", database, id, err)
	}
	return receipt
}
