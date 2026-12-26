//go:build windows

package exec

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"os"

	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"

	"github.com/jeffpierce/gormlin/internal/credentialpaths"
	"github.com/jeffpierce/gormlin/internal/jobprocess"
	"github.com/jeffpierce/gormlin/internal/psec"
	"github.com/jeffpierce/gormlin/internal/sandbox"
	"github.com/jeffpierce/gormlin/internal/seam"
	"github.com/jeffpierce/gormlin/internal/tools"
)

// projectWorld is a project with its neighbours in a temp folder inside this
// user's profile, a scratch stand-in for HKCU\Environment, and the real tool.
type projectWorld struct {
	tool                                               *Tool
	logs                                               *lockedBuffer
	base, project, added, sibling, vault, data, chrome string
	key                                                string
	denied                                             []string
	rules                                              []seam.PermissionRule
}

func newProjectWorld(t *testing.T) *projectWorld {
	t.Helper()
	if err := psec.Supported(); err != nil {
		t.Skip(err)
	}
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	w := &projectWorld{logs: &lockedBuffer{}, base: base}
	for path, name := range map[*string]string{&w.project: "project", &w.added: "added", &w.sibling: "sibling", &w.vault: "vault", &w.data: "data", &w.chrome: "chrome"} {
		*path = filepath.Join(base, name)
		w.file(t, filepath.Join(*path, "file.txt"), "fixture-"+name)
	}
	w.key = scratchEnvironmentKey(t)
	w.denied = []string{w.vault}
	w.rules = []seam.PermissionRule{{Agent: "agent:wintest", Scope: "path:" + w.added, Subject: "fs.read", Level: seam.PermissionAlwaysAllow}}
	log := slog.New(slog.NewTextHandler(w.logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	table, err := ResolveAll(Config{}, log)
	if err != nil {
		t.Fatal(err)
	}
	w.tool = New(table, nil)
	w.tool.confiner = &sandbox.Confiner{Security: func() seam.SecurityConfig { return seam.SecurityConfig{} },
		DataRoot: w.data, DenyRead: []string{w.chrome}, CacheRoot: filepath.Join(base, "cache"), GuardedKeys: []string{w.key}, Log: log,
		ReadProjectBoundary: func(_ context.Context, root string, agent seam.OpaqueID) (*seam.ProjectReadBoundary, error) {
			return credentialpaths.ProjectBoundary(root, w.rules, agent, credentialpaths.Sources{DataRoot: w.data,
				EnrolledFiles: func() ([]string, error) { return w.denied, nil }})
		}}
	return w
}

func (w *projectWorld) file(t *testing.T, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

// scratchEnvironmentKey has a fake value, and the entries for app containers
// that the real environment key has.
func scratchEnvironmentKey(t *testing.T) string {
	t.Helper()
	name := fmt.Sprintf(`Software\GormlinTest%d`, time.Now().UnixNano())
	key, _, err := registry.CreateKey(registry.CURRENT_USER, name, registry.ALL_ACCESS)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { registry.DeleteKey(registry.CURRENT_USER, name) })
	defer key.Close()
	if err := key.SetStringValue("FAKE_API_KEY", "not-a-secret"); err != nil {
		t.Fatal(err)
	}
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		t.Fatal(err)
	}
	sd, err := windows.SecurityDescriptorFromString("D:P(A;OICI;KA;;;" + user.User.Sid.String() + ")(A;OICI;KA;;;SY)(A;OICI;KR;;;AC)" +
		"(A;OICI;KR;;;S-1-15-3-1024-1065365936-1281604716-3511738428-1654721687-432734479-3232135806-4053264122-3456934681)")
	if err != nil {
		t.Fatal(err)
	}
	dacl, _, err := sd.DACL()
	if err != nil {
		t.Fatal(err)
	}
	if err := windows.SetNamedSecurityInfo(`CURRENT_USER\`+name, windows.SE_REGISTRY_KEY,
		windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION, nil, nil, dacl, nil); err != nil {
		t.Fatal(err)
	}
	return name
}

func (w *projectWorld) ctx(t *testing.T) context.Context {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	t.Cleanup(cancel)
	ctx = agentCtx(ctx, w.project, seam.PermissionTierProject)
	execution := tools.ExecutionContextFrom(ctx)
	execution.WorkspaceRoot, execution.OperationID, execution.ToolCallID = w.project, "op-1", "call-1"
	return tools.WithExecutionContext(ctx, execution)
}

// start prepares and launches one command the way a job does.
func (w *projectWorld) start(t *testing.T, p Params) (seam.JobProcess, *lockedBuffer, func()) {
	t.Helper()
	ctx := w.ctx(t)
	prepared, err := w.tool.Prepare(ctx, p)
	if err != nil {
		t.Fatalf("prepare %s: %v", p.Command, err)
	}
	prepared.Spec.Job = seam.JobTarget{JobID: "job-1", JobAttemptID: "attempt-1"}
	out := &lockedBuffer{}
	process, err := jobprocess.NewWithLogger(slog.New(slog.NewTextHandler(w.logs, nil))).Start(ctx, prepared.Spec, func(_ seam.JobOutputSource, b []byte) { out.Write(b) })
	if err != nil {
		prepared.Release()
		t.Fatalf("launch %s: %v", p.Command, err)
	}
	return process, out, func() { process.Close(); prepared.Release() }
}

func (w *projectWorld) run(t *testing.T, p Params) (int64, string) {
	t.Helper()
	process, out, release := w.start(t, p)
	defer release()
	exit, err := process.Wait(w.ctx(t))
	if err != nil || exit.RootExitCode == nil {
		t.Fatalf("wait %s: %+v %v", p.Command, exit, err)
	}
	return *exit.RootExitCode, strings.TrimSpace(out.String())
}

// try runs the actions of TestProjectSandboxChild in one sandboxed process.
func (w *projectWorld) try(t *testing.T, actions ...string) map[string]string {
	t.Helper()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	child := filepath.Join(w.project, "child.exe")
	if _, err := os.Stat(child); err != nil {
		copyFile(t, self, child)
	}
	code, out := w.run(t, Params{Command: child, Args: append([]string{"-test.run=^TestProjectSandboxChild$", "--"}, actions...)})
	_, raw, found := strings.Cut(out, "RESULTS")
	raw, _, _ = strings.Cut(raw, "\n")
	results := map[string]string{}
	if code != 0 || !found || json.Unmarshal([]byte(raw), &results) != nil {
		t.Fatalf("child: exit %d output %q", code, out)
	}
	return results
}

// expect checks which actions worked. A refusal must be Windows' own.
func (w *projectWorld) expect(t *testing.T, want map[string]bool) {
	t.Helper()
	var actions []string
	for action := range want {
		actions = append(actions, action)
	}
	slices.Sort(actions)
	got := w.try(t, actions...)
	for _, action := range actions {
		result := got[action]
		t.Logf("%s -> %s", action, result)
		refused := strings.Contains(result, "Access is denied")
		if want[action] && result != "ok" || !want[action] && !refused {
			t.Errorf("%s: %s, want allowed=%v", action, result, want[action])
		}
	}
}
