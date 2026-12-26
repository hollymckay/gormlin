package gitworktree

import (
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jeffpierce/gormlin/internal/hostgit/hostgittest"
)

// testRepo is a throwaway repository in t.TempDir with one commit. Its f.txt
// goes through a required smudge filter of the user's own, so a checkout fails
// exactly when filter.fail.smudge is set to a failing command.
func testRepo(t *testing.T) (Base, func(args ...string) string) {
	t.Helper()
	hostgittest.Isolate(t, t.TempDir())
	repo := t.TempDir()
	git := func(args ...string) string {
		t.Helper()
		out, err := exec.Command("git", append([]string{"-C", repo, "-c", "user.name=t", "-c", "user.email=t@example.invalid"}, args...)...).CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	git("init", "-q", "-b", "main")
	git("config", "core.hooksPath", filepath.Join(repo, ".git", "test-hooks"))
	git("config", "core.autocrlf", "false")
	git("config", "--global", "filter.fail.clean", "cat")
	git("config", "--global", "filter.fail.smudge", "cat")
	git("config", "--global", "filter.fail.required", "true")
	for name, body := range map[string]string{"f.txt": "x\n", ".gitattributes": "f.txt filter=fail\n"} {
		if err := os.WriteFile(filepath.Join(repo, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	git("add", "f.txt", ".gitattributes")
	git("commit", "-q", "-m", "base")
	top, err := filepath.EvalSymlinks(repo)
	if err != nil {
		t.Fatal(err)
	}
	return Base{Repo: top, Ref: "refs/heads/main", Commit: git("rev-parse", "HEAD")}, git
}

func quietLog() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }
