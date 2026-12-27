//go:build linux

package main

import cef "github.com/jeffpierce/gormlin/internal/browser/cef"

// headlessOzonePlatform selects Chromium's ozone platform that needs no display server; the Linux default, X11, exits with "Missing X server or $DISPLAY".
const headlessOzonePlatform = "ozone-platform=headless"

// Only the Linux cef.Options has PreInitSwitches and StarterOwnsShutdown, so the windowless start's Linux part is registered from this file.
func init() {
	headlessHostOptions = func(opts cef.Options) cef.Options {
		opts.PreInitSwitches = append(opts.PreInitSwitches, headlessOzonePlatform)
		opts.StarterOwnsShutdown = true // runHeadless shuts the host down itself, once
		return opts
	}
}
