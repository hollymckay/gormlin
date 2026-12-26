//go:build windows

package exec

import (
	"log/slog"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/windows/registry"

	"github.com/jeffpierce/gormlin/internal/jobprocess"

	"github.com/jeffpierce/gormlin/internal/seam"
)

// keepRegistry leaves this user's registry as it was: portablepwsh makes keys.
func keepRegistry(t *testing.T) {
	for _, path := range []string{`Software\Gormlin`, `Software\Gormlin\ProjectHKCU`} {
		if key, err := registry.OpenKey(registry.CURRENT_USER, path, registry.QUERY_VALUE); err == nil {
			key.Close()
		} else {
			t.Cleanup(func() { registry.DeleteKey(registry.CURRENT_USER, path) })
		}
	}
}

// Witness for gormlin_bugs:537 with Gormlin's own PowerShell, opt-in because it
// downloads about 110 MB: through Prepare and the job launcher, the path a
// Project command takes, every process it starts stays in the job, carries the
// sandbox token and ends when the job is terminated.
func TestProjectPwshTreeStaysInTheJob(t *testing.T) {
	w := newProjectWorld(t)
	w.realPwsh(t)
	log := slog.New(slog.NewTextHandler(w.logs, nil))
	ctx := w.ctx(t)
	prepared, err := w.tool.Prepare(ctx, Params{Command: "whoami /groups | findstr S-1-16-; Start-Process pwsh -ArgumentList '-NoProfile -Command Start-Sleep 60' -NoNewWindow; pwsh -NoProfile -Command Start-Sleep 60"})
	if err != nil {
		t.Fatalf("prepare: %v", err)
	}
	defer prepared.Release()
	out := &lockedBuffer{}
	proc, err := jobprocess.NewWithLogger(log).Start(ctx, prepared.Spec, func(_ seam.JobOutputSource, b []byte) { out.Write(b) })
	if err != nil {
		t.Fatal(err)
	}
	var tree []treeProc
	defer func() {
		proc.Close()
		for _, p := range tree {
			kill(p)
		}
	}()
	sleepers := func() (n int) {
		for _, p := range tree {
			if strings.EqualFold(p.name, "pwsh.exe") {
				n++
			}
		}
		return n
	}
	for deadline := time.Now().Add(45 * time.Second); sleepers() < 2; time.Sleep(200 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("tree %v output %q", tree, out)
		}
		tree = descendants(proc.Identity().PID)
	}
	time.Sleep(time.Second) // give the escape watch its scans
	if err := proc.Terminate(ctx); err != nil {
		t.Fatal(err)
	}
	exit, err := proc.Wait(ctx)
	t.Logf("wait: err=%v group_empty=%v escaped_seen=%v output drained=%v", err, exit.GroupEmpty, exit.EscapedSeen, exit.OutputDrainComplete)
	if err != nil || !exit.GroupEmpty || len(exit.EscapedSeen) != 0 {
		t.Errorf("the tree left the job: %+v %v", exit, err)
	}
	for _, p := range tree {
		t.Logf("%-12s pid=%d ppid=%d packaged=%v alive=%v image=%s", p.name, p.pid, p.ppid, p.packaged, alive(p), p.image)
		if alive(p) || p.packaged {
			t.Errorf("%s (%d): alive=%v packaged=%v", p.name, p.pid, alive(p), p.packaged)
		}
	}
	if !strings.Contains(out.String(), "S-1-16-4096") {
		t.Errorf("a child does not carry the Low integrity token: %q", out)
	}
	t.Logf("output: %s", out)
}
