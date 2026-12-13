package fs

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"time"

	it "github.com/jeffpierce/gormlin/internal/tools"
)

// One gate covers all in-process fs mutations, including aliases and recursive
// deletes. It deliberately does NOT claim to lock out external programs.
var mutationGate = make(chan struct{}, 1)

func beginMutation(ctx context.Context, action string) (func(), error) {
	if ctx == nil {
		ctx = context.Background()
	}
	started := time.Now()
	select {
	case mutationGate <- struct{}{}:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	if err := ctx.Err(); err != nil {
		<-mutationGate
		return nil, err
	}
	slog.DebugContext(ctx, "fs mutation acquired", "module", fsModule, "action", action,
		"operation_id", string(it.ExecutionContextFrom(ctx).OperationID), "wait_ms", time.Since(started).Milliseconds(),
		"scope", "in_process_fs_mutations")
	return func() { <-mutationGate }, nil
}

type fileSnapshot struct {
	info os.FileInfo
	data []byte
}

func snapshotFile(path string) (*fileSnapshot, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("%q is not a regular file", path)
	}
	data, err := io.ReadAll(f)
	if err != nil {
		return nil, err
	}
	s := &fileSnapshot{info: info, data: data}
	if err := s.check(path); err != nil {
		return nil, err
	}
	return s, nil
}

func (s *fileSnapshot) check(path string) error {
	info, err := os.Stat(path)
	if err == nil && os.SameFile(s.info, info) && info.Mode() == s.info.Mode() && info.ModTime() == s.info.ModTime() {
		data, readErr := os.ReadFile(path)
		if readErr == nil && bytes.Equal(data, s.data) {
			return nil
		}
		err = readErr
	}
	return newToolError(CodeHashMismatch, fmt.Sprintf("the file %q changed while preparing replacement; re-read before retrying; no replacement was published", path), err)
}

// Resolve existing links for content writes; do not replace a symlink itself.
func contentTarget(path string) (string, error) {
	resolved, err := filepath.EvalSymlinks(path)
	if err == nil {
		return resolved, nil
	}
	if _, linkErr := os.Lstat(path); os.IsNotExist(linkErr) {
		return path, nil
	}
	return "", err
}

// flushParent flushes the directory holding path. Tests replace it to reach the
// failure branch, which a healthy filesystem never shows.
var flushParent = syncParent

// recheckContentTarget re-resolves a target that contentTarget already resolved.
// The resolved absolute path is what the rename publishes to, so a symlinked
// ancestor retargeted after resolution would send the write somewhere else.
// Comparing the fresh resolution with the resolved path refuses that redirect.
// A create has no resolvable final name; there both calls return the path
// unchanged, and the write lands in the directory that was resolved to.
func recheckContentTarget(path string) error {
	now, err := contentTarget(path)
	if err == nil && now == path {
		return nil
	}
	return newToolError(CodeHashMismatch, fmt.Sprintf("the write target %q moved after it was resolved; re-read before retrying; no replacement was published", path), err)
}

func removeStage(path string) {
	if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
		slog.Warn("fs staging cleanup failed", "module", fsModule, "path", path, "error", err, "receipt", true)
	}
}

// stagedWrite never truncates the destination. The last recheck detects observed
// external changes, but cannot provide compare-and-swap against external writers.
func stagedWrite(ctx context.Context, path string, data []byte, overwrite bool, before *fileSnapshot) error {
	mode := os.FileMode(0644)
	if before != nil {
		mode = before.info.Mode() & (os.ModePerm | os.ModeSetuid | os.ModeSetgid | os.ModeSticky)
	}
	f, err := os.CreateTemp(filepath.Dir(path), ".gormlin-fs-*")
	if err != nil {
		return err
	}
	stage := f.Name()
	keepStage := false
	defer func() {
		if !keepStage {
			removeStage(stage)
		}
	}()
	if err = f.Close(); err != nil {
		return err
	}
	f, err = os.OpenFile(stage, os.O_WRONLY|os.O_TRUNC, mode)
	if err != nil {
		return err
	}
	_, err = f.Write(data)
	if err == nil {
		err = f.Chmod(mode)
	}
	if err == nil && before != nil {
		err = preserveMetadata(path, stage, before.info)
	}
	if err == nil {
		err = f.Sync()
	}
	closeErr := f.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	// Everything above works on a private stage. Only the recheck and the
	// rename touch the shared path, so only they hold the in-process gate: a
	// slow read, sync or metadata copy no longer stalls every other fs mutation.
	unlock, err := beginMutation(ctx, "publish")
	if err != nil {
		return err
	}
	defer unlock()
	if before != nil {
		if err = before.check(path); err != nil {
			return err
		}
	}
	// path is already resolved whenever an existing file is replaced, so a
	// retargeted ancestor is detectable here, right before publication.
	if overwrite {
		if err = recheckContentTarget(path); err != nil {
			return err
		}
	}
	if err = publishReplacement(stage, path, overwrite); err != nil {
		var uncertain *publicationUncertain
		keepStage = errors.As(err, &uncertain)
		return err
	}
	slog.InfoContext(ctx, "fs replacement published", "module", fsModule, "path", path,
		"overwrite", overwrite, "guarded", before != nil, "external_guard", "prepublication_recheck_not_cas", "receipt", true)
	return nil
}

// Keep the typed mismatch visible through Registry's error-to-transcript path.
func mutationError(message string, err error) error {
	var typed *Error
	if errors.As(err, &typed) {
		return typed
	}
	return newToolError(CodePath, fmt.Sprintf("%s: %v", message, err), err)
}

type publicationUncertain struct{ err error }

func (e *publicationUncertain) Error() string { return e.err.Error() }
func (e *publicationUncertain) Unwrap() error { return e.err }
