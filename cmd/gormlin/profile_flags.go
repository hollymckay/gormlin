package main

import (
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"runtime"

	"github.com/jeffpierce/gormlin/internal/browser/cef"
)

func registerProfileFlags(fs *flag.FlagSet, flags *cliFlags) {
	fs.StringVar(&flags.dataRoot, "data-root", "", "data root directory (default: Windows %LOCALAPPDATA%\\Gormlin; macOS/Linux ~/.gormlin)")
	fs.BoolVar(&flags.browserMockKeychain, "browser-mock-keychain", false, "macOS only: protect the browser profile with Chromium's mock Keychain (a fixed key, effectively plaintext) instead of the real Keychain; reported in the cef.host.start receipt")
	fs.StringVar(&flags.netLog, "net-log", "", "write Chromium's NetLog (default capture mode, no bytes) for this session to the absolute FILE, e.g. C:/logs/net.json or /tmp/net.json; named in the cef.host.start receipt")
	fs.StringVar(&flags.adoptProfileFrom, "adopt-profile-from", "", "copy an existing Gormlin profile into the launch root, preserving the source and any initialized destination")
}

// applyBrowserKeychainFlag turns --browser-mock-keychain into the environment
// the CEF shim reads (and its helper processes inherit). The flag is refused
// where there is no Keychain to mock.
func applyBrowserKeychainFlag(flags cliFlags) error {
	mock, err := browserMockKeychain(flags, runtime.GOOS)
	if err != nil || !mock {
		return err
	}
	return os.Setenv(cef.EnvMockKeychain, "1")
}

// browserMockKeychain says whether the browser uses Chromium's mock Keychain on
// goos. A macOS browser-MCP run always does, because its root is removed at exit
// and a real Safe Storage item made for it would stay in the Keychain forever.
func browserMockKeychain(flags cliFlags, goos string) (bool, error) {
	if flags.browserMockKeychain && goos != "darwin" {
		return false, errors.New("--browser-mock-keychain applies only on macOS")
	}
	return flags.browserMockKeychain || (goos == "darwin" && flags.noWindow && flags.browserMCP), nil
}

// applyNetLogFlag turns --net-log into the environment the CEF shim reads. A
// relative path is refused: Chromium's helpers do not share Gormlin's working
// directory, so only an absolute file path is unambiguous.
func applyNetLogFlag(flags cliFlags) error {
	if flags.netLog == "" {
		if flags.noWindow && flags.browserMCP {
			// An inherited GORMLIN_BROWSER_NET_LOG would make Chromium write outside the private root; the shim skips an empty value.
			return os.Setenv(cef.EnvNetLog, "")
		}
		return nil
	}
	// The headless modes never start the browser, so no NetLog would be written.
	if flags.noWindow || flags.dumpTranscript {
		return errors.New("--net-log needs the browser; --no-window and --dump-transcript do not start it")
	}
	if !filepath.IsAbs(flags.netLog) {
		return fmt.Errorf("--net-log must be an absolute file path (for example --net-log=%s), got %q",
			exampleNetLogPath(), flags.netLog)
	}
	// The shim copies the path byte by byte into a 1024-unit UTF-16 buffer
	// (shim_callhome_switches.c apply_net_log) and skips a longer one, so a
	// longer or non-ASCII path would silently produce no NetLog.
	if len(flags.netLog) > 1023 {
		return fmt.Errorf("--net-log path is %d bytes; at most 1023", len(flags.netLog))
	}
	for i := 0; i < len(flags.netLog); i++ {
		if flags.netLog[i] >= 0x80 {
			return fmt.Errorf("--net-log path must be ASCII, got %q", flags.netLog)
		}
	}
	if info, err := os.Stat(filepath.Dir(flags.netLog)); err != nil || !info.IsDir() {
		return fmt.Errorf("--net-log directory %q does not exist", filepath.Dir(flags.netLog))
	}
	return os.Setenv(cef.EnvNetLog, flags.netLog)
}

func exampleNetLogPath() string {
	if runtime.GOOS == "windows" {
		return `C:\logs\net.json`
	}
	return "/tmp/net.json"
}
