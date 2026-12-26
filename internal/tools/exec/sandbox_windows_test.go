//go:build windows

package exec

import (
	"bytes"
	"context"
	"log/slog"
	"os"
	osexec "os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jeffpierce/gormlin/internal/jobprocess"
	"github.com/jeffpierce/gormlin/internal/sandbox"
	"github.com/jeffpierce/gormlin/internal/seam"
	"github.com/jeffpierce/gormlin/internal/tools"
	"github.com/jeffpierce/gormlin/internal/workspace"
)

// legacyWindowsWriteLimited exercises the Low-integrity path with no tier stamp. Explicit Project access requires a read allowlist.
const legacyWindowsWriteLimited seam.PermissionTier = ""

// agentCtx is an agent call at tier whose workspace is ws.
func agentCtx(parent context.Context, ws string, tier seam.PermissionTier) context.Context {
	ctx := workspace.Override(parent, ws)
	return tools.WithExecutionContext(ctx, tools.ExecutionContext{StandingAgentID: "agent:wintest", PermissionTier: seam.ResolvedPermissionTier{Tier: tier}})
}

type lockedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// winWorld is a fake data root holding a secret, a workspace, a folder outside
// every write root and a tool cache, all under the test's temp folder.
type winWorld struct {
	tool                             *Tool
	logs                             *lockedBuffer
	data, secret, ws, outside, cache string
}

func newWinWorld(t *testing.T) winWorld {
	t.Helper()
	for _, name := range []string{"git", "go", "node", "pwsh"} {
		if _, err := osexec.LookPath(name); err != nil {
			t.Skipf("%s is not installed: %v", name, err)
		}
	}
	base := t.TempDir()
	w := winWorld{logs: &lockedBuffer{}, data: filepath.Join(base, "data"), ws: filepath.Join(base, "ws"),
		outside: filepath.Join(base, "outside"), cache: filepath.Join(base, "cache")}
	w.secret = filepath.Join(w.data, "secret.txt")
	for _, dir := range []string{w.data, w.ws, w.outside} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(w.secret, []byte("data-root-secret"), 0o644); err != nil {
		t.Fatal(err)
	}
	log := slog.New(slog.NewTextHandler(w.logs, nil))
	// The real runtime table: a bare command runs through pwsh, the default.
	table, err := ResolveAll(Config{}, log)
	if err != nil {
		t.Fatal(err)
	}
	w.tool = New(table, nil)
	w.tool.confiner = &sandbox.Confiner{Security: func() seam.SecurityConfig { return seam.SecurityConfig{} },
		DataRoot: w.data, CacheRoot: w.cache, Log: log}
	return w
}

// launch runs one command through Prepare and the job launcher, the path exec
// and background jobs take, and returns its output and exit code.
func (w winWorld) launch(t *testing.T, tier seam.PermissionTier, name string, args ...string) (string, int64) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	ctx = agentCtx(ctx, w.ws, tier)
	prepared, err := w.tool.Prepare(ctx, Params{Command: name, Args: args, Workdir: w.ws})
	if err != nil {
		t.Fatalf("prepare %s: %v", name, err)
	}
	defer prepared.Release()
	want := seam.ConfineLowIntegrity
	if tier == seam.PermissionTierFull {
		want = "" // full access is unconfined
	}
	if prepared.Spec.Confinement != want {
		t.Fatalf("%s at %s declared confinement %q, want %q", name, tier, prepared.Spec.Confinement, want)
	}
	out := &lockedBuffer{}
	proc, err := jobprocess.NewWithLogger(slog.New(slog.NewTextHandler(w.logs, nil))).Start(ctx, prepared.Spec, func(_ seam.JobOutputSource, b []byte) { out.Write(b) })
	if err != nil {
		t.Fatalf("launch %s: %v", name, err)
	}
	defer proc.Close()
	exit, err := proc.Wait(ctx)
	if err != nil || !exit.RootExited || exit.RootExitCode == nil {
		t.Fatalf("wait %s: exit=%+v err=%v", name, exit, err)
	}
	t.Logf("[%s] %s %s -> exit %d: %s", tier, name, strings.Join(args, " "), *exit.RootExitCode, firstLine(out.String()))
	return out.String(), *exit.RootExitCode
}

// longSpelling is p as the sandbox names it to children: it resolves every
// write root (sandbox.go cacheFolder), and on Windows filepath.EvalSymlinks
// returns the long spelling of an 8.3 name (a volume may keep both
// C:\Users\RUNNER~1 and C:\Users\runneradmin).
func longSpelling(t *testing.T, p string) string {
	t.Helper()
	long, err := filepath.EvalSymlinks(p)
	if err != nil {
		t.Fatalf("resolve %q: %v", p, err)
	}
	return long
}

// assertGoCacheUnder launches `go env GOCACHE` write-limited and fails unless
// the child's cache sits in cacheRoot, the tool cache as the confiner was
// given it. Both sides are compared in their long spelling: the child reports
// what the sandbox set, and the sandbox resolves the cache root first, so a
// short-spelled TEMP (the CI runner: C:\Users\RUNNER~1\...) names the same
// folder as its long form and must not read as a different one.
func (w winWorld) assertGoCacheUnder(t *testing.T, cacheRoot string) string {
	t.Helper()
	want := longSpelling(t, cacheRoot)
	out, code := w.launch(t, legacyWindowsWriteLimited, "go", "env", "GOCACHE")
	got := strings.TrimSpace(out)
	if code != 0 || !strings.HasPrefix(got, want+string(os.PathSeparator)) {
		t.Fatalf("write-limited go cache is %q (exit %d), want under %q", out, code, want)
	}
	t.Logf("child go cache %q is under %q, given as %q", got, want, cacheRoot)
	return got
}

func firstLine(s string) string {
	line, _, _ := strings.Cut(strings.TrimSpace(s), "\n")
	return line
}
