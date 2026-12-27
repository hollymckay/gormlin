package main

// boot_browser_setup.go covers private browser directories.

import (
	"log/slog"
	"os"

	"github.com/jeffpierce/gormlin/internal/config"
)

func seedBootRoots(flags cliFlags, profile bootProfile, early *slog.Logger) (cfg config.Config, sources []config.Source, private *headlessRoot, textRoot *os.Root, stage string, err error) {
	cfg, sources, err = resolveBootConfig(flags, profile, early)
	if err != nil {
		stage = "config-seed"
		return
	}
	bootClock.mark("config-resolve")
	// A browser-MCP run reseeds on its private root under the configured one, before anything opens for write.
	if flags.noWindow && flags.browserMCP {
		if restrictBrowserMCPFileMask != nil {
			restrictBrowserMCPFileMask()
		}
		if private, err = openHeadlessRoot(cfg.DataRoot, early); err != nil {
			stage = "headless-root"
			return
		}
		textRoot, err = openBrowserTextRoot(flags.browserMCPTextRoot, private.path)
		if err != nil {
			stage = "browser-mcp-text-root"
			return
		}
	}
	return
}
