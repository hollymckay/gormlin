//go:build windows

package onboardinglocal

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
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
	if _, err := runOwnedCommand(ctx, m, op, installer, "/VERYSILENT", "/NORESTART", "/SUPPRESSMSGBOXES"); err != nil {
		return &Error{Cause: "installer_failed"}
	}
	return nil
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
