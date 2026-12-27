package main

// main_usage.go covers command usage and registration.

import (
	"errors"
	"flag"
	"fmt"

	"github.com/jeffpierce/gormlin/internal/seam"
)

// registryNames renders seam.Registry() — the module-name contract doc.go
// points the CLI at — as the plain strings the diag parser consumes.
func registryNames() []string {
	registry := seam.Registry()
	names := make([]string, len(registry))
	for i, name := range registry {
		names[i] = string(name)
	}
	return names
}

func printUsage(fs *flag.FlagSet) {
	out := fs.Output()
	fmt.Fprintln(out, "usage: gormlin [flags]")
	fmt.Fprintln(out, "  boots the host: diagnostics, configuration, homes, standing conversation,")
	fmt.Fprintln(out, "  then the shell window (unless --no-window or --dump-transcript).")
	fmt.Fprintln(out, "  exit codes: 0 ok, 1 boot failure (typed cause on stderr), 2 usage.")
	fs.PrintDefaults()
}

func (flags *cliFlags) registerBrowserMCP(fs *flag.FlagSet) {
	fs.BoolVar(&flags.browserMCP, "browser-mcp", false, "with --no-window: serve only the browser tool as an MCP server on stdin and stdout")
	fs.Func("browser-mcp-profile", "for a service unit: keep this named profile's sign-ins; the input must be a socket from another account", func(name string) error {
		if !browserMCPProfileName.MatchString(name) {
			return fmt.Errorf("the profile name must match %s", browserMCPProfileName)
		}
		flags.browserMCPProfile = name
		return nil
	})
	fs.BoolVar(&flags.browserMCPPeerOutside, "browser-mcp-peer-outside", false, "with --browser-mcp-profile: the client is outside this process namespace; whoever starts this must have checked the client's account")
	fs.Func("browser-mcp-text-root", "absolute directory for text_file; a caller can type any small text file under this root into any page", func(path string) error {
		if path == "" {
			return errors.New("provide an absolute directory")
		}
		flags.browserMCPTextRoot = path
		return nil
	})
}
