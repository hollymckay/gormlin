package config

import (
	"log/slog"
	"os"
	"path/filepath"
	"testing"

	"github.com/jeffpierce/gormlin/internal/seam"
)

// Auto's router residency is an operator setting, not a hardcoded forever-loaded
// value: a snapshot saved before the field existed normalizes to the default, an
// Admin edit reaches the stored config and the live view, and the boot file key
// lands through the seed.
func TestRoutingDecisionKeepAliveDefaultsAndApplies(t *testing.T) {
	if got := Defaults().RoutingDecisionKeepAlive; got != "30m" {
		t.Fatalf("Defaults().RoutingDecisionKeepAlive = %q, want 30m", got)
	}
	legacy := Defaults()
	legacy.RoutingDecisionKeepAlive = ""
	normalized, err := validateSnapshot(legacy)
	if err != nil {
		t.Fatal(err)
	}
	if normalized.RoutingDecisionKeepAlive != "30m" {
		t.Fatalf("empty RoutingDecisionKeepAlive normalized to %q, want 30m", normalized.RoutingDecisionKeepAlive)
	}
	keepLoaded := "-1m"
	updated, err := applyPatch(Defaults(), seam.ConfigApplyCommand{Source: "admin", Patch: seam.ConfigPatch{General: &seam.GeneralPatch{
		RoutingDecisionKeepAlive: &keepLoaded,
	}}})
	if err != nil {
		t.Fatal(err)
	}
	if updated.RoutingDecisionKeepAlive != "-1m" || generalSettings(updated).RoutingDecisionKeepAlive != "-1m" {
		t.Fatalf("applied keep-alive config = %q, view = %q, want -1m in both",
			updated.RoutingDecisionKeepAlive, generalSettings(updated).RoutingDecisionKeepAlive)
	}
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "gormlin.json"), []byte(`{"routing_decision_keep_alive":"45m"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	seeded, sources, err := SeedWithOptions(Flags{DataRoot: root}, InitialSeedOptions{}, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	if seeded.RoutingDecisionKeepAlive != "45m" {
		t.Fatalf("boot file routing_decision_keep_alive = %q, want 45m", seeded.RoutingDecisionKeepAlive)
	}
	for _, source := range sources {
		if source.Field == "RoutingDecisionKeepAlive" && source.From != "file" {
			t.Fatalf("RoutingDecisionKeepAlive receipt source = %q, want file", source.From)
		}
	}
}
