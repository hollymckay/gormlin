package palace

// crosslink_query_test.go — targeted regression cover for the crosslink read
// surface's wire contract and for the two expensive failures it exists to
// prevent: an endpoint the caller never asked about being reported as MISSING
// (which reads as "that memory is gone" and invites an unlink), and a follow
// answering from a set-scoped projection that a crosslink write has already
// invalidated without moving any Generation digest.
//
// Gormlin-native; nothing ported. The earlier ListCrossDBEdges has no page
// order, no endpoint resolution, no Generation set and no revision, and its tests
// assert through DBManager, which the seam does not have: not carried, covered by
// the value-level assertions here through seam.PalaceCrosslinkQueryService, the
// same surface the palace_crosslink tool calls.
//
// Everything here runs against a fresh temporary store (the first
// fixture). Nothing reads the live profile.

import (
	"context"
	"log/slog"
	"testing"

	"github.com/jeffpierce/gormlin/internal/seam"
)

// crosslinkReadFixture builds prime/vault/attic with one memory each, links
// prime:1 to vault:1 and prime:1 to attic:1, then deletes attic's memory so one
// crosslink is genuinely dangling.
func crosslinkReadFixture(t *testing.T) (context.Context, *Store, seam.PalaceCrosslinkQueryService) {
	t.Helper()
	ctx, store, _ := crosslinkFixture(t)
	citationCreateDatabase(t, store, "attic")
	attic := citationSaveMemory(t, ctx, store, "m3", "attic", 0, "", "attic root", "body")

	strength := 0.5
	if _, err := store.MutateCrosslink(ctx, seam.PalaceCrosslinkMutation{CommandID: "x1", Action: "link",
		SourceDB: "prime", SourceID: 1, TargetDB: "vault", TargetID: 1, RelationType: RelationRelatesTo,
		Strength: &strength}); err != nil {
		t.Fatalf("link prime->vault: %v", err)
	}
	strength = 1.5 // above 1 on purpose: exercises the clamp
	if _, err := store.MutateCrosslink(ctx, seam.PalaceCrosslinkMutation{CommandID: "x2", Action: "link",
		SourceDB: "prime", SourceID: 1, TargetDB: "attic", TargetID: 1, RelationType: RelationSupersedes,
		Strength: &strength}); err != nil {
		t.Fatalf("link prime->attic: %v", err)
	}
	// The crosslink to attic:1 is deliberately left in place across this delete:
	// "Deleting a memory removes its incident same-database edges only", so the
	// cross row survives and becomes dangling.
	if _, err := store.MutateMemory(ctx, seam.PalaceMemoryMutation{CommandID: "d1", Database: "attic",
		Action: "delete", Memory: seam.PalaceMemory{ID: attic.Memory.ID}}); err != nil {
		t.Fatalf("delete attic:1: %v", err)
	}
	return ctx, store, NewCrosslinkService(store, store, slog.Default())
}
