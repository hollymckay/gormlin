package config

import (
	"encoding/json"
	"testing"

	"github.com/jeffpierce/gormlin/internal/seam"
)

func TestComposerHistoryEntriesApplyFileAndLegacyDefault(t *testing.T) {
	cfg := Defaults()
	if cfg.ComposerHistoryEntries != 1024 || generalSettings(cfg).ComposerHistoryEntries != 1024 {
		t.Fatalf("default = %d, want 1024", cfg.ComposerHistoryEntries)
	}
	size := 50
	updated, err := applyPatch(cfg, seam.ConfigApplyCommand{Source: "admin", Patch: seam.ConfigPatch{General: &seam.GeneralPatch{ComposerHistoryEntries: &size}}})
	if err != nil || generalSettings(updated).ComposerHistoryEntries != 50 {
		t.Fatalf("admin apply: %d %v", updated.ComposerHistoryEntries, err)
	}
	raw, _ := json.Marshal(2048)
	fromFile, _, err := applyOneFileValue(updated, seam.ConfigFileValue{Key: "composerHistoryEntries", Value: raw})
	if err != nil || fromFile.ComposerHistoryEntries != 2048 {
		t.Fatalf("file apply: %d %v", fromFile.ComposerHistoryEntries, err)
	}
	legacy := cfg
	legacy.ComposerHistoryEntries = 0
	legacy, err = validateSnapshot(legacy)
	if err != nil || legacy.ComposerHistoryEntries != 1024 {
		t.Fatalf("a config saved before the field lost its default: %d %v", legacy.ComposerHistoryEntries, err)
	}
}

func TestComposerHistoryEntriesRejectOutOfRange(t *testing.T) {
	base := Defaults()
	for _, n := range []int{0, -1, MaxComposerHistoryEntries + 1} {
		if _, err := applyPatch(base, seam.ConfigApplyCommand{Source: "admin", Patch: seam.ConfigPatch{General: &seam.GeneralPatch{ComposerHistoryEntries: &n}}}); err == nil {
			t.Fatalf("%d accepted", n)
		}
		raw, _ := json.Marshal(n)
		if _, _, err := applyOneFileValue(base, seam.ConfigFileValue{Key: "composerHistoryEntries", Value: raw}); err == nil {
			t.Fatalf("file value %d accepted", n)
		}
	}
	for _, n := range []int{1, MaxComposerHistoryEntries} {
		if _, err := applyPatch(base, seam.ConfigApplyCommand{Source: "admin", Patch: seam.ConfigPatch{General: &seam.GeneralPatch{ComposerHistoryEntries: &n}}}); err != nil {
			t.Fatalf("%d refused: %v", n, err)
		}
	}
}
