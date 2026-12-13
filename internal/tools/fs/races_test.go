package fs

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/jeffpierce/gormlin/internal/tools"
	"github.com/jeffpierce/gormlin/internal/workspace"
)

// The approval check catches a swapped tree; even without it, the per-entry
// recheck must refuse to remove a directory that was a file when it was planned.
func TestDeleteRefusesAFileSwappedForAnEmptyDirectory(t *testing.T) {
	project := t.TempDir()
	path := filepath.Join(project, "victim.txt")
	if err := os.WriteFile(path, []byte("data"), 0o600); err != nil {
		t.Fatal(err)
	}
	plan, err := planDelete(context.Background(), project, path, false)
	if err != nil {
		t.Fatal(err)
	}
	defer plan.close()
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(path, 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := plan.execute(context.Background(), true); !errors.Is(err, errDeleteTargetChanged) {
		t.Fatalf("execute after the swap = %v, want errDeleteTargetChanged", err)
	}
	if info, err := os.Lstat(path); err != nil || !info.IsDir() {
		t.Fatalf("swapped directory removed or changed: info=%v err=%v", info, err)
	}
}

// A source changed after it was copied must keep its bytes; an unchanged one is
// removed by the rename, not by a check against the public name.
func TestRetireCopiedSourceRemovesOnlyTheCopiedBytes(t *testing.T) {
	dir := t.TempDir()
	identity := func(path string) *copiedIdentity {
		t.Helper()
		f, err := os.Open(path)
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		info, err := f.Stat()
		if err != nil {
			t.Fatal(err)
		}
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		return &copiedIdentity{info: info, hash: sha256Hex(data)}
	}
	changed := filepath.Join(dir, "changed.txt")
	if err := os.WriteFile(changed, []byte("original"), 0o600); err != nil {
		t.Fatal(err)
	}
	copied := identity(changed)
	if err := os.WriteFile(changed, []byte("written after the copy"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := retireCopiedSource(changed, copied); err == nil {
		t.Fatal("a source changed after its copy was removed")
	}
	if data, err := os.ReadFile(changed); err != nil || string(data) != "written after the copy" {
		t.Fatalf("changed source = %q, %v", data, err)
	}

	removed := filepath.Join(dir, "removed.txt")
	if err := os.WriteFile(removed, []byte("copied"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := retireCopiedSource(removed, identity(removed)); err != nil {
		t.Fatalf("retire unchanged source: %v", err)
	}
	if _, err := os.Stat(removed); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("unchanged source remains: %v", err)
	}
	if leftovers, _ := filepath.Glob(filepath.Join(dir, ".gormlin-move-*")); len(leftovers) != 0 {
		t.Fatalf("private names left behind: %v", leftovers)
	}
}

// A directory replaced by a symlink after resolution would redirect the rename;
// the pre-publication recheck refuses it and nothing is published.
func TestRecheckContentTargetRefusesASwappedAncestor(t *testing.T) {
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	realDir, otherDir := filepath.Join(base, "real"), filepath.Join(base, "other")
	for _, dir := range []string{realDir, otherDir} {
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	target := filepath.Join(realDir, "f.txt")
	if err := os.WriteFile(target, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(otherDir, "f.txt"), []byte("other"), 0o600); err != nil {
		t.Fatal(err)
	}
	resolved, err := contentTarget(target)
	if err != nil {
		t.Fatal(err)
	}
	if err := recheckContentTarget(resolved); err != nil {
		t.Fatalf("unchanged target refused: %v", err)
	}
	if err := os.Rename(realDir, filepath.Join(base, "moved")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(otherDir, realDir); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
	err = recheckContentTarget(resolved)
	var toolErr *Error
	if !errors.As(err, &toolErr) || toolErr.Code != CodeHashMismatch {
		t.Fatalf("swapped ancestor = %v, want a typed %s refusal", err, CodeHashMismatch)
	}
	if err := stagedWrite(context.Background(), resolved, []byte("new"), true, nil); err == nil {
		t.Fatal("stagedWrite published through the swapped directory")
	}
	if data, err := os.ReadFile(filepath.Join(base, "moved", "f.txt")); err != nil || string(data) != "keep" {
		t.Fatalf("original file = %q, %v", data, err)
	}
	if data, err := os.ReadFile(filepath.Join(otherDir, "f.txt")); err != nil || string(data) != "other" {
		t.Fatalf("redirected file = %q, %v", data, err)
	}
}

// A delete is reported as an uncertain publication when its directory cannot be
// flushed, and the flush cause is kept.
func TestDeleteReportsADirectoryFlushFailure(t *testing.T) {
	project := t.TempDir()
	path := filepath.Join(project, "gone.txt")
	if err := os.WriteFile(path, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	flushCause := errors.New("directory flush failed")
	restore := flushParent
	flushParent = func(string) error { return &publicationUncertain{err: flushCause} }
	t.Cleanup(func() { flushParent = restore })
	ctx := workspace.WithRoot(context.Background(), workspace.Root{Path: project})
	_, err := Delete(ctx, map[string]any{"path": "gone.txt"})
	var uncertain tools.EffectUncertain
	if !errors.As(err, &uncertain) || !uncertain.EffectUncertain() {
		t.Fatalf("delete = %v, want an uncertain effect", err)
	}
	if !errors.Is(err, flushCause) {
		t.Fatalf("flush cause dropped: %v", err)
	}
	if _, statErr := os.Stat(path); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("the file was not deleted before the flush failed: %v", statErr)
	}
}

// An append that creates the name flushes its directory and reports a flush
// failure; an append to an existing name changes no directory entry.
func TestAppendCreateReportsADirectoryFlushFailure(t *testing.T) {
	root := t.TempDir()
	ctx := workspace.WithRoot(context.Background(), workspace.Root{Path: root})
	flushCause := errors.New("directory flush failed")
	flushes := 0
	restore := flushParent
	flushParent = func(string) error { flushes++; return &publicationUncertain{err: flushCause} }
	t.Cleanup(func() { flushParent = restore })

	_, err := Write(ctx, map[string]interface{}{"path": "log.txt", "content": "first", "append": true})
	var uncertain tools.EffectUncertain
	if !errors.As(err, &uncertain) || !uncertain.EffectUncertain() || !errors.Is(err, flushCause) {
		t.Fatalf("append create = %v, want an uncertain flush failure", err)
	}
	if data, readErr := os.ReadFile(filepath.Join(root, "log.txt")); readErr != nil || string(data) != "first" {
		t.Fatalf("appended create content = %q, %v", data, readErr)
	}
	flushes = 0
	if _, err := Write(ctx, map[string]interface{}{"path": "log.txt", "content": "+second", "append": true}); err != nil {
		t.Fatalf("append to an existing file: %v", err)
	}
	if flushes != 0 {
		t.Fatalf("append to an existing file flushed its directory %d times", flushes)
	}
}
