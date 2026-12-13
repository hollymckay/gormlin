package fs

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"

	"github.com/jeffpierce/gormlin/internal/tools"
)

const fsModule = "tools.fs"

// Move is the filesystem move action. It follows the old file tool's ordering:
// validate both paths, preserve an existing destination unless overwrite is
// explicit, create the destination parent, then prefer rename over copying.
// It ports the earlier implementation's move, including its copy helper.
func Move(ctx context.Context, params map[string]any) (tools.ToolResult, error) {
	rawSource, err := requireString(params, "source")
	if err != nil {
		return tools.ToolResult{}, err
	}
	rawDestination, err := requireString(params, "destination")
	if err != nil {
		return tools.ToolResult{}, err
	}
	source, err := resolvePath(ctx, rawSource)
	if err != nil {
		return tools.ToolResult{}, err
	}
	destination, err := resolvePath(ctx, rawDestination)
	if err != nil {
		return tools.ToolResult{}, err
	}
	copyMode, err := optionalBool(params, "copy", false)
	if err != nil {
		return tools.ToolResult{}, err
	}
	overwrite, err := optionalBool(params, "overwrite", false)
	if err != nil {
		return tools.ToolResult{}, err
	}

	unlock, err := beginMutation(ctx, "move")
	if err != nil {
		return tools.ToolResult{}, err
	}
	defer unlock()

	slog.DebugContext(ctx, "fs move starting", "module", fsModule,
		"action", "move", "source", source, "destination", destination,
		"copy", copyMode, "overwrite", overwrite)

	// The old tool checked a destination's parent when the destination did not
	// exist (file_move.go:36-47). Workspace policy is centralized in family.go;
	// retain the same parent derivation here for the mkdir and diagnostic path.
	destinationCheck := destination
	if _, statErr := os.Stat(destination); os.IsNotExist(statErr) {
		if parent := filepath.Dir(destination); parent != "" {
			destinationCheck = parent
		}
	}
	if _, statErr := os.Stat(source); statErr != nil {
		slog.InfoContext(ctx, "fs move source unavailable", "module", fsModule, "receipt", true,
			"source", source, "destination_check", destinationCheck, "error", statErr)
		return tools.ToolResult{}, newToolError(CodePath,
			fmt.Sprintf("the source file %q could not be found or accessed", rawSource), statErr)
	}

	if sameErr := rejectSameFile(source, destination); sameErr != nil {
		slog.InfoContext(ctx, "fs move rejected same file", "module", fsModule, "source", source, "destination", destination, "receipt", true)
		return tools.ToolResult{}, mutationError("source and destination identify the same file; no bytes changed", sameErr)
	}
	if _, statErr := os.Lstat(destination); statErr == nil && !overwrite {
		slog.InfoContext(ctx, "fs move destination exists", "module", fsModule, "receipt", true,
			"destination", destination)
		return tools.ToolResult{}, newToolError(CodePath,
			fmt.Sprintf("the destination %q already exists; pass overwrite:true to replace it", rawDestination), nil)
	}

	if parent := filepath.Dir(destination); parent != "" {
		if mkErr := os.MkdirAll(parent, 0o755); mkErr != nil {
			slog.ErrorContext(ctx, "fs move destination parent failed", "module", fsModule,
				"destination", destination, "error", mkErr)
			return tools.ToolResult{}, newToolError(CodePath,
				fmt.Sprintf("the destination directory for %q could not be created", rawDestination), mkErr)
		}
	}

	if copyMode {
		// Explicit copy mode intentionally does not attempt rename, so the
		// cross_filesystem field is omitted: no cross-device result was observed.
		if _, copyErr := copyFile(ctx, source, destination, overwrite); copyErr != nil {
			slog.ErrorContext(ctx, "fs move copy failed", "module", fsModule,
				"source", source, "destination", destination, "error", copyErr)
			return tools.ToolResult{}, mutationError(fmt.Sprintf("the file %q could not be copied to %q", rawSource, rawDestination), copyErr)
		}
		slog.InfoContext(ctx, "fs move copied", "module", fsModule,
			"source", source, "destination", destination)
		return jsonResult(map[string]any{
			"source":      rawSource,
			"destination": rawDestination,
			"copy":        true,
		})
	}

	crossFilesystem := false
	if renameErr := publishFile(source, destination, overwrite); renameErr != nil {
		// file_move.go:87-110 falls back only for a genuine EXDEV. The
		// platform-specific helper follows file_move_windows.go:15-23 on Windows
		// and file_move_unix.go:10-17 on Unix; unrelated rename failures surface.
		if !isEXDEV(renameErr) {
			slog.ErrorContext(ctx, "fs move rename failed", "module", fsModule,
				"source", source, "destination", destination, "error", renameErr)
			return tools.ToolResult{}, mutationError(fmt.Sprintf("the file %q could not be moved to %q", rawSource, rawDestination), renameErr)
		}
		crossFilesystem = true
		copiedSource, copyErr := copyFile(ctx, source, destination, overwrite)
		if copyErr != nil {
			slog.ErrorContext(ctx, "fs move cross-filesystem copy failed", "module", fsModule,
				"source", source, "destination", destination, "error", copyErr)
			return tools.ToolResult{}, mutationError(fmt.Sprintf("the file %q could not be copied to %q for cross-filesystem move", rawSource, rawDestination), copyErr)
		}
		if retireErr := retireCopiedSource(source, copiedSource); retireErr != nil {
			slog.ErrorContext(ctx, "fs move source retirement failed", "module", fsModule,
				"source", source, "destination", destination, "cause", "cross_filesystem_source_retained", "error", retireErr)
			failure := mutationError(fmt.Sprintf("destination %q was written, but source %q was retained", destination, source), retireErr)
			return tools.ToolResult{}, tools.WithUncertainEffect(failure)
		}
	}
	// Flush both directories the move changed. Cross-filesystem moves already
	// flushed the destination when the copy was published.
	if !crossFilesystem {
		if err := syncParent(destination); err != nil {
			return tools.ToolResult{}, mutationError("moved", err)
		}
	}
	if filepath.Dir(source) != filepath.Dir(destination) || crossFilesystem {
		if err := syncParent(source); err != nil {
			return tools.ToolResult{}, mutationError("moved", err)
		}
	}

	slog.InfoContext(ctx, "fs move completed", "module", fsModule,
		"source", source, "destination", destination, "cross_filesystem", crossFilesystem)
	return jsonResult(map[string]any{
		"source":           rawSource,
		"destination":      rawDestination,
		"copy":             false,
		"cross_filesystem": crossFilesystem,
	})
}

// retireCopiedSource removes a source whose bytes are already published at the
// destination, without deleting bytes that changed after the copy. The source
// is first renamed to a private name in its own directory, so the check and the
// removal act on the file this move holds, not on whatever a concurrent writer
// leaves at the public name. A changed source is put back under its own name
// with a no-replace rename and kept.
func retireCopiedSource(source string, copied *copiedIdentity) error {
	private, err := os.CreateTemp(filepath.Dir(source), ".gormlin-move-*")
	if err != nil {
		return err
	}
	privateName := private.Name()
	if closeErr := private.Close(); closeErr != nil {
		removeStage(privateName)
		return closeErr
	}
	if err := os.Rename(source, privateName); err != nil {
		removeStage(privateName)
		return err
	}
	if err := copied.check(privateName); err != nil {
		if restoreErr := publishFile(privateName, source, false); restoreErr != nil {
			return fmt.Errorf("the source %q changed after it was copied and could not be put back under that name; it is retained at %q: %w: %v", source, privateName, err, restoreErr)
		}
		return fmt.Errorf("the source %q changed after it was copied; it was put back and retained: %w", source, err)
	}
	return os.Remove(privateName)
}
