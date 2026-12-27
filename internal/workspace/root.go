// Package workspace resolves and carries the project root for one operation.
package workspace

import (
	"context"
	"fmt"
	"github.com/jeffpierce/gormlin/internal/hostgit"
	"os"
	"path/filepath"
	"strings"
)

const (
	// SourceGitToplevel identifies a root returned by git.
	SourceGitToplevel = "git-toplevel"
	// SourceLaunchDir identifies the launch-directory fallback.
	SourceLaunchDir = "launch-dir"
	// SourceOverride identifies a per-operation root override.
	SourceOverride = "override"
	// SourceDefaultFolder identifies the folder Gormlin makes in the person's home.
	SourceDefaultFolder = "default-folder"
)

// Root is the resolved project directory and the authority that supplied it.
type Root struct {
	Path   string
	Source string
}

// GarbageError reports a successful git root lookup whose output is not a
// usable absolute directory. Cause is retained for errors.Is/errors.As.
type GarbageError struct {
	Path   string
	Reason string
	Cause  error
}

func (e *GarbageError) Error() string {
	if e == nil {
		return "workspace: git returned a garbage root"
	}
	if e.Reason == "" {
		return fmt.Sprintf("workspace: git returned a garbage root %q", e.Path)
	}
	return fmt.Sprintf("workspace: git returned a garbage root %q: %s", e.Path, e.Reason)
}

func (e *GarbageError) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.Cause
}

// Resolve finds the project root for launchDir. A non-empty Override on ctx
// wins; otherwise git is asked for its enclosing top-level directory. Git
// failures are treated as "not a repository" and fall back to launchDir.
//
// The git command is deliberately started in launchDir. This
// ports the old application's project-root rule: the operator may start from
// release\ inside the repository, but tools must still stand at the project
// root rather than among release artifacts.
//
// The earlier implementation applied the same rule per operation, and its
// "workspace, when non-empty, wins" wording is kept here.
// The boot join should emit one receipt after this call:
// slog.InfoContext(ctx, "workspace root", "module", "tools", "path", root.Path, "source", root.Source)
func Resolve(ctx context.Context, launchDir string) (Root, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if path := overrideFromContext(ctx); path != "" {
		return Root{Path: path, Source: SourceOverride}, nil
	}

	result, err := hostgit.Run(ctx, hostgit.Request{Dir: launchDir, Args: []string{"rev-parse", "--show-toplevel"}})
	if err == nil {
		return gitRoot(result.Stdout)
	}
	if ctx.Err() != nil {
		return Root{}, ctx.Err()
	}

	return Root{Path: launchDir, Source: SourceLaunchDir}, nil
}

// Override returns a context whose non-empty root path takes precedence over
// discovery for this operation. The path is intentionally not checked here:
// the override is caller-owned input, while malformed git output is the
// condition Resolve must reject with GarbageError.
func Override(ctx context.Context, path string) context.Context {
	return context.WithValue(ctx, overrideKey{}, path)
}

// WithRoot returns a context carrying an already resolved root.
func WithRoot(ctx context.Context, root Root) context.Context {
	return context.WithValue(ctx, rootKey{}, root)
}

// WithDefaultRoot attaches the boot root only when the operation has not
// already pinned an override or carried root. Accepted message work uses this
// boundary so an explicit per-operation workspace survives registry stamping.
func WithDefaultRoot(ctx context.Context, root Root) context.Context {
	if overrideFromContext(ctx) != "" {
		return ctx
	}
	if _, ok := ctx.Value(rootKey{}).(Root); ok {
		return ctx
	}
	return WithRoot(ctx, root)
}

// PinnedRoot reports a root explicitly attached by an operation or host
// composition. Callers that have a static boot fallback can distinguish it
// from the process-directory fallback returned by RootFromContext.
func PinnedRoot(ctx context.Context) (Root, bool) {
	if path := overrideFromContext(ctx); path != "" {
		return Root{Path: path, Source: SourceOverride}, true
	}
	if ctx != nil {
		if root, ok := ctx.Value(rootKey{}).(Root); ok {
			return root, true
		}
	}
	return Root{}, false
}

// ValidatePath checks a trusted workspace selection without changing process
// state. Missing or unmounted roots are errors; callers must not fall back to
// another repository after an explicit selection fails.
func ValidatePath(path string) error {
	if !filepath.IsAbs(path) {
		return fmt.Errorf("workspace: path is not absolute")
	}
	info, err := os.Stat(path)
	if err != nil {
		return fmt.Errorf("workspace: path is unavailable: %w", err)
	}
	if !info.IsDir() {
		return fmt.Errorf("workspace: path is not a directory")
	}
	return nil
}

// RootFromContext returns the operation's override or carried root. When no
// root was carried, it reports the current process directory as launch-dir so
// callers remain usable before boot has attached an explicit Root.
func RootFromContext(ctx context.Context) Root {
	if path := overrideFromContext(ctx); path != "" {
		return Root{Path: path, Source: SourceOverride}
	}
	if ctx != nil {
		if root, ok := ctx.Value(rootKey{}).(Root); ok {
			return root
		}
	}
	path, err := os.Getwd()
	if err != nil {
		return Root{}
	}
	return Root{Path: path, Source: SourceLaunchDir}
}

type overrideKey struct{}
type rootKey struct{}

func overrideFromContext(ctx context.Context) string {
	if ctx == nil {
		return ""
	}
	if path, ok := ctx.Value(overrideKey{}).(string); ok {
		return path
	}
	return ""
}

func gitRoot(output []byte) (Root, error) {
	candidate := filepath.FromSlash(strings.TrimSpace(string(output)))
	if !filepath.IsAbs(candidate) {
		return Root{}, &GarbageError{Path: candidate, Reason: "path is not absolute"}
	}

	path := filepath.Clean(candidate)
	info, err := os.Stat(path)
	if err != nil {
		return Root{}, &GarbageError{
			Path:   path,
			Reason: "path does not exist or cannot be inspected",
			Cause:  err,
		}
	}
	if !info.IsDir() {
		return Root{}, &GarbageError{Path: path, Reason: "path is not a directory"}
	}
	return Root{Path: path, Source: SourceGitToplevel}, nil
}
