package main

import (
	"fmt"
	"io"
	"log/slog"
	"os"

	"github.com/jeffpierce/gormlin/internal/computeruse"
	"github.com/jeffpierce/gormlin/internal/config"
)

// This explicit helper mode runs before CEF, config, profiles and the homes.
// It is the same packaged executable, contained by the host's process owner.
func computerUseWorkerMain(args []string, stdout, stderr io.Writer) (bool, int) {
	if len(args) == 0 || args[0] != "--computer-use-worker" {
		return false, 0
	}
	if len(args) != 2 {
		fmt.Fprintln(stderr, "computer-use worker requires one request file")
		return true, exitUsage
	}
	if err := computeruse.RunWorker(args[1], stdout); err != nil {
		fmt.Fprintln(stderr, "computer-use worker failed:", err)
		return true, exitFailure
	}
	return true, exitOK
}

// computerUsePermissionsMain is the helper mode behind the macOS permissions window: a fresh
// process prints the permission bits it holds and exits, before CEF, config and the homes.
func computerUsePermissionsMain(args []string, stdout io.Writer) (bool, int) {
	if len(args) == 0 || len(args) > 2 || args[0] != computeruse.PermissionsFlag {
		return false, 0
	}
	fmt.Fprintln(stdout, computeruse.OSPermissions(len(args) == 2 && args[1] == computeruse.ListScreenRecording))
	return true, exitOK
}

// computerUseHolders reads the live holder list from the config authority at
// every decision, so an edit applies to the next call without a restart.
func computerUseHolders(authority *config.Authority) func() []string {
	if authority == nil {
		return nil
	}
	return func() []string { return append([]string(nil), authority.Current().Config.ComputerUseHolders...) }
}

func newComputerUse(dataRoot string, log *slog.Logger) (*computeruse.Service, error) {
	exe, err := os.Executable()
	if err != nil {
		return nil, err
	}
	backend := computeruse.NewWorkerBackend(exe, dataRoot, log)
	service, err := computeruse.New(backend, computeruse.NewIndicator(), log)
	if err != nil {
		_ = backend.Close()
		return nil, err
	}
	// Off the boot path: reading the macOS permissions must never hold up the window.
	go computeruse.ResetStaleOSPermissions(log)
	service.SetFirstNeeded(func() {
		computeruse.RequestOSPermissions(log)
	})
	return service, nil
}
