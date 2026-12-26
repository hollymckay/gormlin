package palace

// crosslink_mutation_test.go — targeted regression cover for the crosslink
// command's wire contract and for the two expensive failures it exists to
// prevent: a crosslink write that moves a per-database snapshot, and a lost
// reply that turns a retry into a second row.
//
// Gormlin-native; nothing ported. The earlier cross-edge tests
// assert through DBManager/Engine, which the seam
// does not have, so they are not carried over: covered by these
// value-level assertions through seam.PalaceCrosslinkMutationService, the same
// surface the tool calls.
//
// Everything here runs against a fresh temporary store (the first
// fixture). Nothing reads the live profile.

import (
	"context"

	"log/slog"

	"testing"
)

// crosslinkOpen opens a store on dir and closes it when the test ends. Every
// store this file opens is closed: an open store can still write dir after the
// test body returns (the citation sweep and its retry loop write the catalog,
// _gormlin-meta.gob, on a goroutine), which races t.TempDir's removal and fails
// the test with "directory not empty". Close stops that work.
func crosslinkOpen(t *testing.T, ctx context.Context, dir string) *Store {
	t.Helper()
	store, err := Open(ctx, dir, "prime", slog.Default())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	return store
}

func crosslinkFixture(t *testing.T) (context.Context, *Store, string) {
	t.Helper()
	ctx := context.Background()
	dir := t.TempDir()
	store := crosslinkOpen(t, ctx, dir)
	citationCreateDatabase(t, store, "vault")
	citationSaveMemory(t, ctx, store, "m1", "prime", 0, "", "prime root", "body")
	citationSaveMemory(t, ctx, store, "m2", "vault", 0, "", "vault root", "body")
	return ctx, store, dir
}
