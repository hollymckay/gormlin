package toolface

// families_crosslink_test.go — targeted regression cover for the one fact the
// phase-2c crosslink refuter recorded as open: "tool-face doesn't mount
// palace_crosslink". palace_crosslink must be a KnownFamilies name, must mount
// when both of its halves are present, and must be reported unavailable — not
// silently skipped and not mounted as a handler that would panic — when either
// half is missing.
//
// Gormlin-native; nothing ported.

import (
	"context"
	"testing"

	"github.com/jeffpierce/gormlin/internal/seam"
	"github.com/jeffpierce/gormlin/internal/tools/palacecrosslink"
	"github.com/jeffpierce/gormlin/internal/tools/palacegraph"
	"github.com/jeffpierce/gormlin/internal/tools/palaceindex"
	"github.com/jeffpierce/gormlin/internal/tools/palacememory"
	"github.com/jeffpierce/gormlin/internal/tools/palacesemantic"
)

type stubCrosslinkReader struct{}

func (stubCrosslinkReader) QueryCrosslinks(context.Context, seam.PalaceCrosslinkQuery) (seam.PalaceCrosslinkPage, error) {
	return seam.PalaceCrosslinkPage{}, nil
}

func (stubCrosslinkReader) FollowCrosslinks(context.Context, seam.PalaceCrosslinkFollow) (seam.PalaceCrosslinkFollowPage, error) {
	return seam.PalaceCrosslinkFollowPage{}, nil
}

type stubCrosslinkWriter struct{}

func (stubCrosslinkWriter) MutateCrosslink(context.Context, seam.PalaceCrosslinkMutation) (seam.PalaceCrosslinkReceipt, error) {
	return seam.PalaceCrosslinkReceipt{}, nil
}

// The four stubs below exist only so the all-five mount below can prove the
// LISTING, which is what the refuter measured. None of them is called.
type stubGraphReader struct{}

func (stubGraphReader) QueryGraph(context.Context, seam.PalaceGraphQuery) (seam.PalaceGraphPage, error) {
	return seam.PalaceGraphPage{}, nil
}

type stubGraphWriter struct{}

func (stubGraphWriter) MutateGraph(context.Context, seam.PalaceGraphMutation) (seam.PalaceGraphReceipt, error) {
	return seam.PalaceGraphReceipt{}, nil
}

type stubSemantic struct{}

func (stubSemantic) EmbedMemory(context.Context, seam.PalaceEmbedRequest) (seam.PalaceEmbedReceipt, error) {
	return seam.PalaceEmbedReceipt{}, nil
}

func (stubSemantic) SearchMemories(context.Context, seam.PalaceSemanticQuery) (seam.PalaceSemanticPage, error) {
	return seam.PalaceSemanticPage{}, nil
}

type stubIndex struct{}

func (stubIndex) StartIndex(context.Context, seam.PalaceIndexStart) (seam.PalaceIndexRun, error) {
	return seam.PalaceIndexRun{}, nil
}

func (stubIndex) ReadIndex(context.Context, seam.PalaceIndexQuery) (seam.PalaceIndexStatus, error) {
	return seam.PalaceIndexStatus{}, nil
}

func (stubIndex) ControlIndex(context.Context, seam.PalaceIndexControl) (seam.PalaceIndexRun, error) {
	return seam.PalaceIndexRun{}, nil
}

func TestKnownFamiliesIncludesCrosslinkBesideTheOtherFour(t *testing.T) {
	known := make(map[string]bool)
	for _, name := range KnownFamilies() {
		known[name] = true
	}
	for _, name := range []string{
		palacecrosslink.FamilyName, palacegraph.FamilyName,
		palaceindex.FamilyName, palacememory.FamilyName, palacesemantic.FamilyName,
	} {
		if !known[name] {
			t.Fatalf("%s is not a mountable family; KnownFamilies = %v", name, KnownFamilies())
		}
	}
}

// TestMountedListShowsCrosslinkBesideTheOtherFour is the phase-2c refuter's
// finding turned into an assertion: a face that names all five Palace families
// serves five tools, with palace_crosslink among them.
func TestMountedListShowsCrosslinkBesideTheOtherFour(t *testing.T) {
	names := []string{palacegraph.FamilyName, palaceindex.FamilyName, palacememory.FamilyName,
		palacesemantic.FamilyName, palacecrosslink.FamilyName}
	registry, mounted, unavailable := MountFamilies(names, FamilyDeps{
		Memory: &recordingMemory{}, GraphQuery: stubGraphReader{}, GraphMutation: stubGraphWriter{},
		Semantic: stubSemantic{}, Index: stubIndex{},
		CrosslinkQuery: stubCrosslinkReader{}, CrosslinkMutation: stubCrosslinkWriter{},
	})
	if len(mounted) != len(names) || len(unavailable) != 0 {
		t.Fatalf("mounted = %v unavailable = %v, want all five mounted", mounted, unavailable)
	}
	listed := make(map[string]bool)
	for _, definition := range registry.Definitions() {
		listed[definition.Name] = true
	}
	for _, name := range names {
		if !listed[name] {
			t.Fatalf("tools/list would not show %s; listed = %v", name, listed)
		}
	}
}

func TestMountCrosslinkFamilyNeedsBothHalves(t *testing.T) {
	registry, mounted, unavailable := MountFamilies([]string{palacecrosslink.FamilyName}, FamilyDeps{
		CrosslinkQuery: stubCrosslinkReader{}, CrosslinkMutation: stubCrosslinkWriter{}})
	if len(mounted) != 1 || mounted[0] != palacecrosslink.FamilyName || len(unavailable) != 0 {
		t.Fatalf("mount = %v unavailable = %v, want exactly [%s]", mounted, unavailable, palacecrosslink.FamilyName)
	}
	definitions := registry.Definitions()
	found := false
	for _, definition := range definitions {
		if definition.Name == palacecrosslink.FamilyName {
			found = true
		}
	}
	if !found {
		t.Fatalf("tools/list would not show %s; definitions = %+v", palacecrosslink.FamilyName, definitions)
	}

	// Either half absent reports the family unavailable rather than serving a
	// listing whose actions refuse one by one.
	for _, deps := range []FamilyDeps{
		{CrosslinkQuery: stubCrosslinkReader{}},
		{CrosslinkMutation: stubCrosslinkWriter{}},
		{},
	} {
		_, mounted, unavailable := MountFamilies([]string{palacecrosslink.FamilyName}, deps)
		if len(mounted) != 0 || len(unavailable) != 1 || unavailable[0] != palacecrosslink.FamilyName {
			t.Fatalf("half-wired mount = %v unavailable = %v, want unavailable [%s]",
				mounted, unavailable, palacecrosslink.FamilyName)
		}
	}
}

func (stubIndex) EstimateIndex(context.Context, seam.PalaceIndexEstimateQuery) (seam.PalaceIndexEstimate, error) {
	return seam.PalaceIndexEstimate{}, nil
}
