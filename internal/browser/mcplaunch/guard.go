package mcplaunch

import (
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

// BrowserMCPArgument detects protocol runs before flag parsing so version output cannot reach stdout.
func BrowserMCPArgument(args []string) bool {
	for _, a := range args {
		if name, _, _ := strings.Cut(strings.TrimLeft(a, "-"), "="); name == "browser-mcp" && strings.HasPrefix(a, "-") {
			return true
		}
	}
	return false
}

// Guard checks the managed launch arguments before start can initialize CEF.
func Guard(args []string, cwd func() (fs.FileInfo, error), stat func(string) (fs.FileInfo, error), stderr io.Writer, start func() int) int {
	if !BrowserMCPArgument(args) || allowed(args, cwd, stat) {
		return start()
	}
	fmt.Fprintln(stderr, "gormlin: --browser-mcp refused: this working directory is not one the browser MCP may start in; it must match an absolute --browser-mcp-dir")
	return 2
}

func allowed(args []string, cwd func() (fs.FileInfo, error), stat func(string) (fs.FileInfo, error)) bool {
	dir, err := cwd()
	if err != nil {
		return false
	}
	match := false
	for _, arg := range args {
		name, path, _ := strings.Cut(arg, "=")
		if name != "--browser-mcp-dir" && name != "-browser-mcp-dir" {
			continue
		}
		// A malformed later entry invalidates the launch even after an exact match.
		if !filepath.IsAbs(path) {
			return false
		}
		if entry, err := stat(path); err == nil && os.SameFile(dir, entry) {
			match = true
		}
	}
	return match
}
