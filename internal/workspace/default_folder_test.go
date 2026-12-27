package workspace

import (
	"os"
	"path/filepath"
	"testing"
)

func TestDefaultFolderIsMadeOnceAndKept(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	want := Root{Path: filepath.Join(home, "Gormlin"), Source: SourceDefaultFolder}
	for start := 1; start <= 2; start++ {
		if got, err := DefaultFolder(); err != nil || got != want {
			t.Fatalf("start %d: %+v, %v; want %+v", start, got, err, want)
		}
		if err := os.WriteFile(filepath.Join(want.Path, "notes.txt"), []byte("mine"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if kept, err := os.ReadFile(filepath.Join(want.Path, "notes.txt")); err != nil || string(kept) != "mine" {
		t.Fatalf("the folder's own file: %q, %v", kept, err)
	}
}
