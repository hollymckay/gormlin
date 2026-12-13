package skills

import (
	"bytes"
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

var wantBundled = []string{"browser", "computer-use", "deep-research", "exec-fs", "how-gormlin-works", "jobs-dag", "palace", "web-search-fetch"}

func TestScanListsBundledSkillsWithoutDiagnostics(t *testing.T) {
	catalog, err := Scan(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(catalog.Diagnostics) != 0 {
		t.Fatalf("bundled skills must parse clean, got %+v", catalog.Diagnostics)
	}
	var got []string
	for _, s := range catalog.Skills {
		got = append(got, s.Name)
		if !strings.HasPrefix(s.Path, BundledPrefix) || s.FullText == "" {
			t.Fatalf("skill %s: path %q empty text %v", s.Name, s.Path, s.FullText == "")
		}
	}
	if strings.Join(got, ",") != strings.Join(wantBundled, ",") {
		t.Fatalf("got %v want %v", got, wantBundled)
	}
}

func TestUserSkillOverridesBundledAndIsLogged(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "browser")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	text := "---\nname: browser\ndescription: my own browser notes\n---\nuser body\n"
	if err := os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
	var logs bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	defer slog.SetDefault(previous)

	catalog, err := Scan(context.Background(), []string{root})
	if err != nil {
		t.Fatal(err)
	}
	var found *Skill
	for i := range catalog.Skills {
		if catalog.Skills[i].Name == "browser" {
			found = &catalog.Skills[i]
		}
	}
	if found == nil || found.Description != "my own browser notes" || strings.HasPrefix(found.Path, BundledPrefix) {
		t.Fatalf("user skill did not win: %+v", found)
	}
	if len(catalog.Skills) != len(wantBundled) {
		t.Fatalf("override must replace, not add: %d skills", len(catalog.Skills))
	}
	if !strings.Contains(logs.String(), "user skill overrides bundled skill") || !strings.Contains(logs.String(), "skill_name=browser") {
		t.Fatalf("override not logged: %s", logs.String())
	}
}
