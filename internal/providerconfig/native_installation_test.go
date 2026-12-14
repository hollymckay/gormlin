package providerconfig

import (
	"path/filepath"
	"testing"
)

// A route enrolled from the Store (MSIX) Codex app names that package's
// executable. It is the same desktop installation, located by the CLI path the
// app records, not a pinned entrypoint.
func TestCodexInstallationForWindowsAppsExecutable(t *testing.T) {
	path := `C:\Program Files\WindowsApps\OpenAI.Codex_26.1209.4107.0_x64__2p2nqsd0c76g0\app\resources\codex.exe`
	got := CodexInstallationForPath(path)
	if got.Kind != InstallationCodexDesktop || got.Path != path {
		t.Fatalf("Store package executable = %+v; want kind %q and path %q", got, InstallationCodexDesktop, path)
	}
	lower := `c:\program files\windowsapps\openai.codex_1.0\app\resources\CODEX.EXE`
	if got := CodexInstallationForPath(lower); got.Kind != InstallationCodexDesktop {
		t.Fatalf("case-folded Store package executable = %+v; want kind %q", got, InstallationCodexDesktop)
	}
	for _, shape := range []string{
		`C:\Program Files\WindowsApps\OpenAI.Codex_1.0\codex.exe`,
		`C:\Program Files\WindowsApps\OpenAI.Other_1.0\app\resources\codex.exe`,
	} {
		if got := CodexInstallationForPath(shape); got.Kind != InstallationEntrypoint {
			t.Fatalf("%q = %+v; want kind %q", shape, got, InstallationEntrypoint)
		}
	}
}

// The older content-addressed layout still resolves to its versioned bin root.
func TestCodexInstallationForLegacyDesktopPaths(t *testing.T) {
	bin := filepath.Join("C:", "Users", "person", "AppData", "Local", "OpenAI", "Codex", "bin")
	if got := CodexInstallationForPath(bin); got.Kind != InstallationCodexDesktop || got.Path != bin {
		t.Fatalf("bin root = %+v; want kind %q and path %q", got, InstallationCodexDesktop, bin)
	}
	versioned := filepath.Join(bin, "1a2b3c", "codex.exe")
	if got := CodexInstallationForPath(versioned); got.Kind != InstallationCodexDesktop || got.Path != bin {
		t.Fatalf("versioned executable = %+v; want kind %q and path %q", got, InstallationCodexDesktop, bin)
	}
}
