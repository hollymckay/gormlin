package providerhost

import (
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/jeffpierce/gormlin/internal/providerconfig"
)

const (
	codexInstallConfigProvenance = "config:CODEX_CLI_PATH"
	codexInstallEnvProvenance    = "env:CODEX_CLI_PATH"
	codexInstallPathProvenance   = "selection:path"
	codexInstallObservedVersion  = "managed_install_modification"
)

// recordedInstallationCandidate is one recorded CLI location and the source
// that named it, so the candidate log says which record won without a second
// read.
type recordedInstallationCandidate struct {
	path   string
	source string
}

// resolveCodexInstallation resolves a stable installation identity to the
// executable that can be used now. Entrypoints keep their selected locator and
// are followed on every call. Desktop installations follow the CLI path the
// Codex app records for itself, where the app writes that path itself
// (~/.codex/config.toml first, then CODEX_CLI_PATH), wherever the value points:
// a Store (MSIX) package keeps its executable under a versioned WindowsApps
// directory whose name changes on every update. When nothing is recorded, the
// saved path itself is used if it is an executable, and the newest version
// directory under it is the fallback for the older content-addressed layout.
func resolveCodexInstallation(selection providerconfig.NativeInstallation, log *slog.Logger, operationID string) codexSearch {
	if log == nil {
		log = slog.Default()
	}
	result := codexSearch{Completed: true, AppBundleChecked: runtime.GOOS == "darwin"}
	if err := selection.Validate(); err != nil {
		log.Debug("codex installation selection rejected", "module", "providerhost", "operation_id", operationID,
			"kind", selection.Kind, "path", selection.Path, "cause", err.Error())
		return result
	}
	if !filepath.IsAbs(selection.Path) {
		log.Debug("codex installation selection rejected", "module", "providerhost", "operation_id", operationID,
			"kind", selection.Kind, "path", selection.Path, "cause", "installation path must be absolute")
		return result
	}
	result.Installation = selection
	if selection.Kind == providerconfig.InstallationEntrypoint {
		path := selection.Path
		if runtime.GOOS == "darwin" {
			if inner, ok := codexAppBundleExecutable(path); ok {
				path = inner
			}
		}
		resolved, reason := resolveCodexCandidate(path)
		result.Candidates = 1
		result.Path = resolved
		log.Debug("codex installation entrypoint resolved", "module", "providerhost", "operation_id", operationID,
			"installation", selection.Path, "candidate", path, "resolved", resolved,
			"pinnable", resolved != "", "reason", string(reason), "provenance", "selected_entrypoint")
		return logCodexSearch(log, operationID, result)
	}

	root := filepath.Clean(selection.Path)
	for _, recorded := range recordedInstallationCandidates() {
		result.Candidates++
		resolved, reason := resolveCodexCandidate(recorded.path)
		log.Debug("codex managed installation candidate", "module", "providerhost", "operation_id", operationID,
			"installation_root", root, "candidate", recorded.path, "resolved", resolved,
			"pinnable", resolved != "", "reason", string(reason), "provenance", recorded.source)
		if resolved != "" {
			result.Path = resolved
			return logCodexSearch(log, operationID, result)
		}
	}

	// The saved path is the executable itself when the route was enrolled from a
	// Store (MSIX) package, and the version directory's parent otherwise.
	result.Candidates++
	resolved, reason := resolveCodexCandidate(root)
	log.Debug("codex managed installation saved path", "module", "providerhost", "operation_id", operationID,
		"installation_root", root, "candidate", root, "resolved", resolved,
		"pinnable", resolved != "", "reason", string(reason), "provenance", codexInstallPathProvenance)
	if resolved != "" {
		result.Path = resolved
		return logCodexSearch(log, operationID, result)
	}

	candidate, modified, ok := newestManagedCodexVersion(root)
	if ok {
		result.Candidates++
		resolved, reason := resolveCodexCandidate(candidate)
		log.Debug("codex managed installation selected by modification", "module", "providerhost", "operation_id", operationID,
			"installation_root", root, "candidate", candidate, "modified", modified.ModTime().UTC().Format("2006-01-02T15:04:05.999999999Z"),
			"resolved", resolved, "pinnable", resolved != "", "reason", string(reason),
			"provenance", codexInstallObservedVersion, "selection_basis", "version_directory_modification_time")
		if resolved != "" {
			result.Path = resolved
		}
	}
	return logCodexSearch(log, operationID, result)
}

// recordedInstallationCandidates are the recorded CLI locations, in the order
// the Codex app's own record outranks the process environment. Each value is
// taken as written, whichever directory it names: the app rewrites this record
// when an update moves its executable.
func recordedInstallationCandidates() []recordedInstallationCandidate {
	var out []recordedInstallationCandidate
	if home, err := os.UserHomeDir(); err == nil && strings.TrimSpace(home) != "" {
		if configured, ok := codexCLIPathFromConfig(filepath.Join(home, codexConfigDir, codexConfigFile)); ok {
			out = append(out, recordedInstallationCandidate{path: configured, source: codexInstallConfigProvenance})
		}
	}
	if value := strings.TrimSpace(os.Getenv(codexCLIPathKey)); value != "" {
		out = append(out, recordedInstallationCandidate{path: strings.Trim(value, `"'`), source: codexInstallEnvProvenance})
	}
	return out
}

// recordedManagedCodexInstallation lets current config identify the stable
// desktop install before a process environment that may have frozen an old
// version. Environment is a fallback locator only when config has no managed
// installation path.
func recordedManagedCodexInstallation() (providerconfig.NativeInstallation, bool) {
	if home, err := os.UserHomeDir(); err == nil && strings.TrimSpace(home) != "" {
		if configured, ok := codexCLIPathFromConfig(filepath.Join(home, codexConfigDir, codexConfigFile)); ok {
			installation := providerconfig.CodexInstallationForPath(configured)
			if installation.Kind == providerconfig.InstallationCodexDesktop {
				return installation, true
			}
		}
	}
	if value := strings.TrimSpace(os.Getenv(codexCLIPathKey)); value != "" {
		installation := providerconfig.CodexInstallationForPath(strings.Trim(value, `"'`))
		if installation.Kind == providerconfig.InstallationCodexDesktop {
			return installation, true
		}
	}
	return providerconfig.NativeInstallation{}, false
}

// newestManagedCodexVersion uses filesystem modification observations rather
// than content-addressed directory names. Ties choose the first sorted entry,
// making repeated observations stable without treating hashes as versions.
func newestManagedCodexVersion(root string) (string, os.FileInfo, bool) {
	entries, err := os.ReadDir(root)
	if err != nil {
		return "", nil, false
	}
	var selected string
	var selectedInfo os.FileInfo
	for i, entry := range entries {
		if i >= codexSiblingEntryLimit {
			break
		}
		if !entry.IsDir() {
			continue
		}
		directory := filepath.Join(root, entry.Name())
		info, err := os.Stat(directory)
		if err != nil || !info.IsDir() {
			continue
		}
		candidate := filepath.Join(directory, "codex.exe")
		if resolved, _ := resolveCodexCandidate(candidate); resolved == "" {
			continue
		}
		if selectedInfo == nil || info.ModTime().After(selectedInfo.ModTime()) {
			selected, selectedInfo = candidate, info
		}
	}
	return selected, selectedInfo, selectedInfo != nil
}
