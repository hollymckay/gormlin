package mcplaunch

import (
	"bytes"
	"io/fs"
	"os"
	"path/filepath"
	"testing"
)

func checkLaunch(t *testing.T, dir string, args []string, wantCalls, wantCode int, wantErr string) {
	t.Helper()
	var stderr bytes.Buffer
	calls := 0
	code := Guard(args, func() (fs.FileInfo, error) { return os.Stat(dir) }, os.Stat, &stderr, func() int {
		calls++
		return 17
	})
	if calls != wantCalls || code != wantCode || stderr.String() != wantErr {
		t.Fatalf("starts=%d exit=%d stderr=%q; want %d, %d, %q", calls, code, stderr.String(), wantCalls, wantCode, wantErr)
	}
}

// Both managed directories and their aliases can launch without changing ordinary runs.
func TestBrowserMCPLaunchDirAllowed(t *testing.T) {
	first, second := t.TempDir(), t.TempDir()
	link := filepath.Join(t.TempDir(), "alias")
	if err := os.Symlink(first, link); err != nil {
		t.Fatal(err)
	}
	args := []string{"--browser-mcp", "--browser-mcp-dir=" + first, "--browser-mcp-dir=" + second}
	for _, tc := range []struct {
		name, dir string
		args      []string
	}{
		{"first", first, args},
		{"second", second, args},
		{"alias", link, args},
		{"ordinary", t.TempDir(), nil},
	} {
		t.Run(tc.name, func(t *testing.T) { checkLaunch(t, tc.dir, tc.args, 1, 17, "") })
	}
}

// Every refused launch gives the same instruction and never starts the engine.
func TestBrowserMCPLaunchDirRefused(t *testing.T) {
	const refusal = "gormlin: --browser-mcp refused: this working directory is not one the browser MCP may start in; it must match an absolute --browser-mcp-dir\n"
	root, client := t.TempDir(), t.TempDir()
	first := filepath.Join(root, "first")
	subdir := filepath.Join(first, "child")
	removed := t.TempDir()
	for _, dir := range []string{first, subdir, first + "2"} {
		if err := os.Mkdir(dir, 0700); err != nil {
			t.Fatal(err)
		}
	}
	link := filepath.Join(root, "alias")
	if err := os.Symlink(client, link); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(removed); err != nil {
		t.Fatal(err)
	}
	allow := "--browser-mcp-dir=" + first
	for _, tc := range []struct {
		name, dir string
		flags     []string
	}{
		{"client", client, []string{allow}},
		{"subdir", subdir, []string{allow}},
		{"sibling", first + "2", []string{allow}},
		{"alias", link, []string{allow}},
		{"removed", removed, []string{allow}},
		{"missing", first, nil},
		{"relative", first, []string{"--browser-mcp-dir=rel"}},
		{"empty", first, []string{"--browser-mcp-dir="}},
		{"invalidAfterMatch", first, []string{allow, "--browser-mcp-dir=rel"}},
		{"unreadableEntry", first, []string{"--browser-mcp-dir=" + removed}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			checkLaunch(t, tc.dir, append([]string{"--browser-mcp"}, tc.flags...), 0, 2, refusal)
		})
	}
}
