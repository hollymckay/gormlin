package providerconfig

import (
	"fmt"
	"path/filepath"
	"strings"
)

// NativeInstallation identifies an installation, not the version resolved for a
// particular process. Entrypoints may be stable wrappers or application bundles.
type NativeInstallation struct {
	Kind string `json:"kind"`
	Path string `json:"path"`
}

const (
	InstallationCodexDesktop = "codex-desktop"
	InstallationEntrypoint   = "entrypoint"
)

// ProcessSettings has one authoritative wire shape: the selected installation.
type ProcessSettings struct {
	SchemaVersion      int                 `json:"schema_version"`
	Installation       *NativeInstallation `json:"installation,omitempty"`
	ProtocolContractID string              `json:"protocol_contract_id,omitempty"`
}

// CodexInstallationForPath upgrades a legacy path without accessing the machine.
// The desktop updater owns bin/<version>/codex.exe; the stable locator is bin.
// A Store (MSIX) package installs under WindowsApps\OpenAI.Codex_<version>_...
// and keeps its executable there, so that executable is the locator: the
// resolver follows the CLI path the app records for itself, which an update
// rewrites, instead of pinning a package directory that disappears.
func CodexInstallationForPath(path string) NativeInstallation {
	path = filepath.Clean(strings.TrimSpace(path))
	if windowsAppsCodexExecutable(path) {
		return NativeInstallation{Kind: InstallationCodexDesktop, Path: path}
	}
	if strings.EqualFold(filepath.Base(path), "bin") &&
		strings.EqualFold(filepath.Base(filepath.Dir(path)), "Codex") &&
		strings.EqualFold(filepath.Base(filepath.Dir(filepath.Dir(path))), "OpenAI") {
		return NativeInstallation{Kind: InstallationCodexDesktop, Path: path}
	}
	version := filepath.Dir(path)
	bin := filepath.Dir(version)
	codex := filepath.Dir(bin)
	if strings.EqualFold(filepath.Base(path), "codex.exe") &&
		strings.EqualFold(filepath.Base(bin), "bin") &&
		strings.EqualFold(filepath.Base(codex), "Codex") &&
		strings.EqualFold(filepath.Base(filepath.Dir(codex)), "OpenAI") {
		return NativeInstallation{Kind: InstallationCodexDesktop, Path: bin}
	}
	return NativeInstallation{Kind: InstallationEntrypoint, Path: path}
}

// windowsAppsCodexExecutable reports the Store (MSIX) package layout:
// <root>\WindowsApps\OpenAI.Codex_<version>\app\resources\codex.exe. It is a
// path-shape check only, so it reads no directory and needs no package access.
func windowsAppsCodexExecutable(path string) bool {
	parts := pathSegments(path)
	if len(parts) < 6 {
		return false
	}
	last := len(parts) - 1
	return strings.EqualFold(parts[last], "codex.exe") &&
		strings.EqualFold(parts[last-1], "resources") &&
		strings.EqualFold(parts[last-2], "app") &&
		strings.HasPrefix(strings.ToLower(parts[last-3]), "openai.codex_") &&
		strings.EqualFold(parts[last-4], "WindowsApps")
}

// pathSegments splits on either separator, because this classification is a
// shape check that must read the same value on every host.
func pathSegments(path string) []string {
	return strings.FieldsFunc(path, func(r rune) bool { return r == '/' || r == '\\' })
}

func (i NativeInstallation) Validate() error {
	if i.Kind != InstallationCodexDesktop && i.Kind != InstallationEntrypoint {
		return fmt.Errorf("unknown native installation kind")
	}
	if err := boundedDisplayText(i.Path, "installation.path", 2048); err != nil {
		return err
	}
	if strings.ContainsAny(i.Path, "{}%$") {
		return fmt.Errorf("installation path must be literal")
	}
	return nil
}

func (s ProcessSettings) SelectedInstallation() (NativeInstallation, error) {
	if s.Installation == nil {
		return NativeInstallation{}, fmt.Errorf("a native installation is required")
	}
	return *s.Installation, s.Installation.Validate()
}
