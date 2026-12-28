//go:build windows

package onboardinglocal

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/jeffpierce/gormlin/internal/seam"
)

type windowsInstaller struct{}

func newPlatformInstaller() platformInstaller { return windowsInstaller{} }

func (windowsInstaller) observe(_ context.Context, _ *Manager, _ *operation) installObservation {
	obs := installObservation{platform: "windows", state: "missing", available: true,
		effects: []string{"Download the official signed Ollama installer.", "Install Ollama in your Windows user account without administrator privileges.", "Start Ollama now and whenever Gormlin starts, and pull the configured embedding model."}}
	local := os.Getenv("LOCALAPPDATA")
	if local == "" {
		obs.state, obs.available, obs.cause = "unavailable", false, "install_location_unavailable"
		return obs
	}
	obs.appPath = existingExecutable(filepath.Join(local, "Programs", "Ollama", "ollama.exe"), filepath.Join(local, "Ollama", "ollama.exe"))
	if obs.appPath != "" {
		obs.state, obs.place = "installed", filepath.Dir(obs.appPath)
	}
	return obs
}

func (windowsInstaller) install(ctx context.Context, m *Manager, op *operation) error {
	staging, _, err := m.createSetupStage(op, os.TempDir(), "gormlin-ollama-", "", "download_stage")
	if err != nil {
		if errors.Is(err, errSetupStageParentUnsupported) {
			return &Error{Cause: "install_staging_unsupported"}
		}
		return &Error{Cause: "install_staging_failed"}
	}
	defer func() { _ = m.removeOwnedPath(op, staging) }()
	installer := filepath.Join(staging, "OllamaSetup.exe")
	if err := m.downloadWindowsSetup(ctx, staging); err != nil {
		return err
	}
	if err := verifyOllamaSignature(ctx, m, op, installer); err != nil {
		return &Error{Cause: "installer_signature_invalid"}
	}
	if err := runOllamaSetup(ctx, m, op, installer); err != nil {
		return &Error{Cause: "installer_failed"}
	}
	return nil
}

// runOllamaSetup waits for the installer alone. The installer opens the Ollama app when it is done, and a wait for
// everything it started, as runOwnedCommand has, then never ends: setup said "Downloading Ollama" for good. That app is
// ended here, and setup starts the server it looks after, as on the Mac and Linux.
func runOllamaSetup(ctx context.Context, m *Manager, op *operation, installer string) error {
	var output boundedOutput
	process, err, _ := m.launchOwned(ctx, op, "", seam.JobProcessSpec{Executable: installer, Args: []string{"/VERYSILENT", "/NORESTART", "/SUPPRESSMSGBOXES"}}, output.write)
	if process == nil {
		return err
	}
	settle := func(cause error) error {
		if _, cleanupErr, settled := m.settleProcess(op, process, true); !settled {
			return errors.Join(cause, cleanupErr)
		}
		return cause
	}
	if err != nil {
		return settle(err)
	}
	observer, ok := process.(seam.JobRootExitObserver)
	if !ok {
		return settle(errors.New("the end of the installer cannot be observed"))
	}
	waitCtx, stop := context.WithCancel(ctx)
	defer stop()
	type ending struct {
		exit seam.JobProcessExit
		err  error
	}
	all := make(chan ending, 1)
	go func() {
		exit, waitErr := process.Wait(waitCtx)
		all <- ending{exit, waitErr}
	}()
	ticker := time.NewTicker(250 * time.Millisecond)
	defer ticker.Stop()
	for {
		var code int64
		select {
		case end := <-all:
			if end.err != nil {
				return settle(end.err)
			}
			if end.exit.RootExitCode == nil {
				return settle(errors.New("the installer's exit code was not observed"))
			}
			code = *end.exit.RootExitCode
		case <-ticker.C:
			notice, ended := observer.RootExitNotice()
			if !ended {
				continue
			}
			code = notice.RootExitCode
		}
		if code != 0 {
			return settle(fmt.Errorf("the installer exited with status %d", code))
		}
		return settle(nil)
	}
}

func (windowsInstaller) start(ctx context.Context, m *Manager, op *operation, executable string) error {
	if !filepath.IsAbs(executable) || !strings.EqualFold(filepath.Base(executable), "ollama.exe") {
		return &Error{Cause: "install_launch_failed"}
	}
	host, ok := ownedOllamaHost(op.endpoint)
	if !ok {
		return &Error{Cause: "owned_endpoint_unsupported"}
	}
	env := withOwnedEnvironment(os.Environ(), "OLLAMA_HOST", host, true)
	m.log.Info("starting owned Ollama server", "module", "onboarding.local", "operation_id", operationID(op), "config_revision", op.revision, "target", host)
	if err := startOwnedCommandWithEnv(ctx, m, op, executable, env, "serve"); err != nil {
		return &Error{Cause: "install_launch_failed"}
	}
	return nil
}

func verifyOllamaSignature(ctx context.Context, m *Manager, op *operation, path string) error {
	powershell := filepath.Join(os.Getenv("SystemRoot"), "System32", "WindowsPowerShell", "v1.0", "powershell.exe")
	quoted := strings.ReplaceAll(path, "'", "''")
	script := "$s=Get-AuthenticodeSignature -LiteralPath '" + quoted + "'; if ($s.Status -ne 'Valid' -or $s.SignerCertificate.Subject -notmatch 'O=Ollama Inc.') { exit 1 }"
	if _, err := runOwnedCommand(ctx, m, op, powershell, "-NoProfile", "-NonInteractive", "-Command", script); err != nil {
		return fmt.Errorf("installer signer did not validate")
	}
	return nil
}
