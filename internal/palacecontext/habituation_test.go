package palacecontext

import (
	"slices"
	"testing"

	"github.com/jeffpierce/gormlin/internal/seam"
)

// The whiff searches every routed role; sessions and handoff go to the
// low-budget list (gormlin_bugs:532).
func TestWhiffRequestCoversEveryRoutedRole(t *testing.T) {
	req := whiffRequestFor(seam.PalaceBootstrapScope{Personal: "prime", About: "jeff", Project: "gormlin",
		Shared: "gormlin", Sessions: "prime_sessions", Handoff: "prime_handoff"}, "prime", "prime")
	if !slices.Equal(req.Primary, []string{"prime", "jeff", "gormlin"}) ||
		!slices.Equal(req.Secondary, []string{"prime_sessions", "prime_handoff"}) || req.Profile != "prime" {
		t.Fatalf("whiff scope = %+v", req)
	}
	fallback := whiffRequestFor(seam.PalaceBootstrapScope{}, "solo", "")
	if !slices.Equal(fallback.Primary, []string{"solo"}) || len(fallback.Secondary) != 0 {
		t.Fatalf("unrouted turn scope = %+v", fallback)
	}
}
