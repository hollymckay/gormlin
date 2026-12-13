package fs

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"path/filepath"

	"github.com/jeffpierce/gormlin/internal/tools"
	"github.com/jeffpierce/gormlin/internal/workspace"
)

// Delete is the filesystem delete action. A directory is never removed unless
// recursive:true is explicit. The source file_delete.go:13-59 removed an empty
// directory implicitly; this clean-room action keeps the safer explicit flag.
func Delete(ctx context.Context, params map[string]any) (tools.ToolResult, error) {
	rawPath, err := requireString(params, "path")
	if err != nil {
		return tools.ToolResult{}, err
	}
	path, err := resolvePath(ctx, rawPath)
	if err != nil {
		return tools.ToolResult{}, err
	}
	recursive, err := optionalBool(params, "recursive", false)
	if err != nil {
		return tools.ToolResult{}, err
	}

	project := tools.ExecutionContextFrom(ctx).WorkspaceRoot
	if project == "" {
		root, _ := workspace.PinnedRoot(ctx)
		project = root.Path
	}
	plan, err := planDelete(ctx, project, path, recursive)
	if err != nil {
		var typed *Error
		if errors.As(err, &typed) {
			return tools.ToolResult{}, err
		}
		slog.InfoContext(ctx, "fs delete path unavailable", "module", fsModule, "receipt", true, "path", path, "error", err)
		return tools.ToolResult{}, newToolError(CodePath,
			fmt.Sprintf("the path %q could not be found or accessed", rawPath), err)
	}
	defer plan.close()
	var unlock func()
	defer func() {
		if unlock != nil {
			unlock()
		}
	}()
	lockDelete := func(ctx context.Context) error {
		if unlock != nil {
			return newToolError(CodeDenied, "This deletion cannot be authorized twice.", nil)
		}
		var err error
		unlock, err = beginMutation(ctx, "delete")
		return err
	}
	if plan.external {
		verified := false
		if err := tools.ApproveExactEffect(ctx, plan.effect(), func(ctx context.Context) error {
			if err := lockDelete(ctx); err != nil {
				return err
			}
			if err := plan.check(ctx); err != nil {
				return err
			}
			verified = true
			return nil
		}); err != nil {
			return tools.ToolResult{}, err
		}
		if !verified {
			return tools.ToolResult{}, newToolError(CodeDenied, "The approved deletion could not be verified. No files were deleted.", nil)
		}
	} else if err := lockDelete(ctx); err != nil {
		return tools.ToolResult{}, err
	}

	if err := tools.CheckExecutionOperatorGrant(ctx); err != nil {
		return tools.ToolResult{}, err
	}
	slog.DebugContext(ctx, "fs delete starting", "module", fsModule,
		"action", "delete", "path", path, "recursive", recursive)
	if removed, err := plan.execute(ctx, plan.external); err != nil {
		if removed == 0 && errors.Is(err, errDeleteTargetChanged) {
			slog.InfoContext(ctx, "fs delete target changed", "module", fsModule, "receipt", true, "cause", "delete_target_changed")
			return tools.ToolResult{}, newToolError(CodeDenied, errDeleteTargetChanged.Error(), nil)
		}
		slog.ErrorContext(ctx, "fs delete failed", "module", fsModule, "path", path, "entries_removed", removed, "error", err)
		failure := newToolError(CodePath, fmt.Sprintf("The path %q could not be fully deleted.", rawPath), err)
		if removed != 0 {
			failure = newToolError(CodePath, fmt.Sprintf("The deletion stopped before completion. Some entries at %q may already have been deleted.", rawPath), err)
			return tools.ToolResult{}, tools.WithUncertainEffect(failure)
		}
		return tools.ToolResult{}, failure
	}
	// The removal of the name is a directory change; until that directory
	// reaches disk a power loss can restore it. A flush failure is reported
	// like any other uncertain publication, never dropped.
	if flushErr := flushParent(filepath.Join(plan.parent, plan.leaf)); flushErr != nil {
		slog.WarnContext(ctx, "fs delete directory flush failed", "module", fsModule, "receipt", true, "cause", "delete_dir_flush_failed", "path", path, "error", flushErr)
		failure := newToolError(CodePath, fmt.Sprintf("The path %q was deleted, but its directory could not be flushed to disk; the deletion may not survive a power loss.", rawPath), flushErr)
		return tools.ToolResult{}, tools.WithUncertainEffect(failure)
	}
	if plan.entries[0].info.IsDir() {
		slog.InfoContext(ctx, "fs delete directory completed", "module", fsModule, "path", path, "recursive", true)
		return jsonResult(map[string]any{"path": rawPath, "deleted": true, "type": "directory", "recursive": true})
	}
	slog.InfoContext(ctx, "fs delete file completed", "module", fsModule, "path", path)
	return jsonResult(map[string]any{"path": rawPath, "deleted": true, "type": "file"})
}

// resolvePath is shared by mutation actions and makes workspace-root authority
// explicit. RootFromContext is the workspace-root sibling seam; its stand-in is
// named and temporary until that sibling is joined.
func resolvePath(ctx context.Context, raw string) (string, error) {
	root := workspace.RootFromContext(ctx)
	if root.Path == "" {
		return "", newToolError(CodePath, "workspace root is unavailable", nil)
	}
	if filepath.IsAbs(raw) {
		return filepath.Clean(raw), nil
	}
	return filepath.Clean(filepath.Join(root.Path, raw)), nil
}
