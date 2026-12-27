package main

// boot_browser.go covers private worker roots.

import (
	"errors"
	"log/slog"
	"os"
	"path/filepath"
)

// restrictBrowserMCPFileMask is set where a browser-MCP run keeps downloads, whose files CEF makes with what the mask leaves.
var restrictBrowserMCPFileMask func()

func openBrowserTextRoot(path, private string) (*os.Root, error) {
	if path == "" {
		return nil, nil
	}
	if !filepath.IsAbs(path) {
		return nil, errors.New("--browser-mcp-text-root requires an absolute directory")
	}
	// Catch configuration mistakes lexically; only the open handle confines reads.
	for _, pair := range [][2]string{{path, private}, {private, path}} {
		if rel, err := filepath.Rel(pair[0], pair[1]); err == nil && filepath.IsLocal(rel) {
			return nil, errors.New("keep --browser-mcp-text-root separate from the private data root")
		}
	}
	root, err := os.OpenRoot(path)
	if err != nil {
		return nil, errors.New("--browser-mcp-text-root must name an accessible directory")
	}
	return root, nil
}

func withBrowserProfile(compose browserMCPCompose, bound *browserMCPProfileBinding) browserMCPCompose {
	return func(host headlessHost, dataRoot string, log *slog.Logger) (browserMCPWorker, error) {
		worker, err := compose(host, dataRoot, log)
		worker.profile = bound
		return worker, err
	}
}

func withBrowserTextRoot(compose browserMCPCompose, root *os.Root) browserMCPCompose {
	return func(host headlessHost, dataRoot string, log *slog.Logger) (browserMCPWorker, error) {
		worker, err := compose(host, dataRoot, log)
		worker.textRoot = root
		return worker, err
	}
}
