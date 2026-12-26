package fs

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// gormlin_bugs:81: a gitignored file matching the pattern must be named, not
// silently counted, and include_ignored must bring it back.
func TestListNamesGitignoredMatchesAndIncludeIgnored(t *testing.T) {
	dir := t.TempDir()
	for name, body := range map[string]string{".gitignore": "/CLAUDE.md\n", "CLAUDE.md": "rules", "other.go": "x"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	res, err := List(context.Background(), map[string]interface{}{"pattern": "{CLAUDE.md,AGENTS.md}", "path": dir})
	if err != nil {
		t.Fatal(err)
	}
	got := resultMap(t, res.Content)
	names, _ := got["ignored_matches"].([]interface{})
	if got["count"] != float64(0) || len(names) != 1 || names[0] != "CLAUDE.md" || !strings.Contains(got["notice"].(string), "include_ignored") {
		t.Fatalf("zero result must name the gitignored match: %v", got)
	}
	res, err = List(context.Background(), map[string]interface{}{"pattern": "CLAUDE.md", "path": dir, "include_ignored": true})
	if err != nil {
		t.Fatal(err)
	}
	if got := resultMap(t, res.Content); got["count"] != float64(1) || got["notice"] != nil {
		t.Fatalf("include_ignored should list the file: %v", got)
	}
}

// gormlin_bugs:65: a budget hit returns the matches found so far with
// complete:false and the reason; a binary file costs only its sniff head.
func TestSearchBudgetReturnsPartialMatches(t *testing.T) {
	dir := t.TempDir()
	for _, name := range []string{"a.txt", "b.txt", "c.txt"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("needle\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(dir, "blob.bin"), append([]byte{0}, make([]byte, 1<<20)...), 0o600); err != nil {
		t.Fatal(err)
	}
	old := searchMaxFiles
	searchMaxFiles = 2
	defer func() { searchMaxFiles = old }()
	res, err := Search(context.Background(), map[string]interface{}{"pattern": "needle", "path": dir, "limit": 0})
	if err != nil {
		t.Fatal(err)
	}
	got := resultMap(t, res.Content)
	if got["stopped"] != "files_budget" || got["complete"] != false || got["examined"] != float64(2) {
		t.Fatalf("budget stop must be reported: %v", got)
	}
	blob, err := os.Open(filepath.Join(dir, "blob.bin"))
	if err != nil {
		t.Fatal(err)
	}
	defer blob.Close()
	data, binary, n, err := readSearchFile(blob)
	if err != nil || !binary || data != nil || n != binarySniffBytes {
		t.Fatalf("binary file should cost only the sniff head: binary=%v n=%d err=%v", binary, n, err)
	}
}
