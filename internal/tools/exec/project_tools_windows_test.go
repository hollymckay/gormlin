//go:build windows

package exec

import (
	"context"

	"log/slog"

	"os"

	"path/filepath"

	"testing"

	"github.com/jeffpierce/gormlin/internal/portablepwsh"
)

// realPwsh gives the tool Gormlin's own PowerShell, downloaded when the test
// is asked to.
func (w *projectWorld) realPwsh(t *testing.T) string {
	t.Helper()
	if os.Getenv("GORMLIN_WITNESS_PORTABLE_PWSH") != "1" {
		t.Skip("downloads PowerShell from GitHub; set GORMLIN_WITNESS_PORTABLE_PWSH=1 to run it")
	}
	keepRegistry(t)
	log := slog.New(slog.NewTextHandler(w.logs, nil))
	manager := portablepwsh.New(filepath.Join(w.base, "runtimes"), log)
	w.tool.projectPwsh = func(ctx context.Context, progress func(string)) (ProjectShell, error) {
		ready, err := manager.Ensure(ctx, progress)
		return ProjectShell{Pwsh: ready.Pwsh, HookEnv: ready.HookEnv()}, err
	}
	ready, err := manager.Ensure(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	return ready.Pwsh
}
