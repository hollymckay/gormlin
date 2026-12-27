package main

// main.go covers command execution.

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"runtime"

	"github.com/jeffpierce/gormlin/internal/diag"

	"github.com/jeffpierce/gormlin/internal/browser/mcplaunch"
)

func main() { os.Exit(runMain()) }

var browserEntry func(io.Writer, io.Writer) (int, bool)

var browserFront func(args []string, profile string, outside bool, stdout, stderr io.Writer) int

var admittedEngine bool

// The standalone entry and the Windows CEF bootstrap callback share the
// same route. Return to bootstrap.exe rather than calling ExitProcess from
// its DLL: CEF still has native post-return cleanup to perform.
func runMain() int {
	if handled, code := sendInput(os.Args[1:]); handled {
		return code
	}
	markProcessStart()
	stdout, stderr := launchConsoleWriters()
	if browserEntry != nil && !isCEFChildProcess() {
		if code, handled := browserEntry(stdout, stderr); handled {
			return code
		}
	}
	return runHost(stdout, stderr)
}

func runHost(stdout, stderr io.Writer) int {
	if !mcplaunch.BrowserMCPArgument(os.Args[1:]) && earlyVersion(os.Args[1:], stdout) {
		return exitOK
	}
	return mcplaunch.Guard(os.Args[1:], func() (os.FileInfo, error) { return os.Stat(".") }, os.Stat, stderr, func() int {
		gate, gateErr, childExit := runCEFProcessGate()
		if childExit != nil {
			return *childExit
		}
		applyProcessAppIdentity()
		return runOnPlatform(os.Args[1:], stdout, stderr, gate, gateErr)
	})
}

// run parses the operational-mode flags and dispatches. The CLI contract is
// cmd/gormlin/doc.go: --debug accepts only registered names from
// seam.Registry, --debug=all is an explicit opt-in, --debug-list discovers
// the names, an unknown name is rejected, and a bare --debug prints usage
// instead of enabling everything.
func run(args []string, stdout, stderr io.Writer, gate Gate, gateErr error) int {
	// A bare trailing --debug never reaches the flag parser with an empty
	// value (stdlib reports a missing argument), so route that one form to
	// the diag leaf's typed usage error here.
	if len(args) > 0 {
		if last := args[len(args)-1]; last == "--debug" || last == "-debug" {
			_, err := diag.ParseDebugFlag("", registryNames())
			fmt.Fprintf(stderr, "gormlin (%T): %v\n", err, err)
			return exitUsage
		}
	}

	fs := flag.NewFlagSet("gormlin", flag.ContinueOnError)
	fs.SetOutput(stderr)
	var flags cliFlags
	registerProviderFlags(fs, &flags)
	registerToolFaceFlags(fs, &flags)
	registerProfileFlags(fs, &flags)
	registerDefaultBrowserFlag(fs, &flags)
	fs.StringVar(&flags.remoteListen, "remote-listen", "", "serve the application to a browser at this HTTP address")
	fs.StringVar(&flags.debug, "debug", "", "comma-separated list of registered debug modules, or all")
	fs.StringVar(&flags.logLevel, "log-level", "", "logging level: trace, debug, info, warn or error (default warn); seeds the same setting as Admin > General > Logging")
	fs.BoolVar(&flags.debugList, "debug-list", false, "print the registered debug module names and exit")
	fs.BoolVar(&flags.showVersion, "version", false, "print the version and exit")
	fs.BoolVar(&flags.dumpTranscript, "dump-transcript", false, "print the standing main transcript as unredacted JSON (may contain secrets) and exit")
	fs.BoolVar(&flags.noWindow, "no-window", false, "boot headless: run the boot stages without opening the shell window")
	flags.registerBrowserMCP(fs)
	fs.String("browser-mcp-dir", "", "allow browser MCP startup in this absolute directory (repeatable)")
	fs.BoolVar(&flags.restartRunning, "restart-running", false, "ask the running app for this profile to quit, then start this build after it releases the profile")
	fs.BoolVar(&flags.noActivationRegistration, "no-activation-registration", false,
		"Windows diagnostics only: skip OS gormlin: protocol registration; keep the local activation listener and routing")
	fs.StringVar(&flags.autorunStage, "autorun-stage", "",
		"diagnostics only: open the named Stage tab on boot (valid: browser)")
	fs.IntVar(&flags.exitAfterSeconds, "exit-after-seconds", -1,
		"diagnostics only: skip startup error dialogs and shut down N seconds after boot (0 = immediately, unset = interactive)")
	fs.IntVar(&flags.dumpGoroutinesAfterSeconds, "dump-goroutines-after-seconds", 0,
		"diagnostics only: write every goroutine's stack to <data-root>/logs/goroutines-<unix>.txt N seconds after boot (0 = never)")
	fs.IntVar(&flags.cpuProfileAfterSeconds, "cpu-profile-after-seconds", 0,
		"diagnostics only: start a CPU profile N seconds after boot, written to <data-root>/logs/cpu-<unix>.pprof (0 = from boot; omitted = never)")
	fs.IntVar(&flags.cpuProfileSeconds, "cpu-profile-seconds", 30, "diagnostics only: how long the CPU profile runs")
	fs.StringVar(&flags.heapProfileAt, "heap-profile-at-seconds", "",
		"diagnostics only: write a heap profile at each of these seconds after boot (comma-separated, e.g. 30,120,300) to <data-root>/logs/heap-<n>s-<unix>.pprof")
	fs.Uint64Var(&flags.heapProfileThresholdMiB, "heap-profile-threshold-mib", runtimeWarnHeapInuse>>20,
		"capture the host heap when sampled heap use reaches this many MiB (0 disables automatic capture)")
	fs.Float64Var(&flags.cpuProfileThresholdCores, "cpu-profile-threshold-cores", 0.5,
		"record a 60 s CPU profile to <data-root>/logs/cpu-high-<unix>.pprof when the host used this many cores on average over a 3-minute runtime receipt (at most one per 30 minutes; 0 disables)")
	fs.Usage = func() { printUsage(fs) }
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return exitOK
		}
		// The parser already printed its error and the usage text.
		return exitUsage
	}
	fs.Visit(func(f *flag.Flag) {
		switch f.Name {
		case "debug":
			flags.debugSet = true
		case "log-level":
			flags.logLevelSet = true
		case "cpu-profile-after-seconds":
			flags.cpuProfileSet = true
		}
	})
	// A link, an HTML file or a notification click the OS hands over never
	// takes the console of the program that asked the OS to open it.
	_, notificationLaunch := activationArgument(fs.Args())
	_, linkLaunch, linkTooLong := openTargetArgument(fs.Args())
	settleLaunchConsole(notificationLaunch || linkLaunch || linkTooLong)

	// Checked before anything writes stdout, which under --browser-mcp carries only protocol lines:
	// each refused mode prints there, and an adoption claims its root with an activation listener.
	if flags.browserMCPTextRoot != "" && !flags.browserMCP {
		fmt.Fprintln(stderr, "gormlin: --browser-mcp-text-root requires --browser-mcp")
		return exitUsage
	}
	if flags.browserMCPProfile != "" && (!flags.browserMCP || browserMCPServiceProfile == nil) {
		fmt.Fprintln(stderr, "gormlin: --browser-mcp-profile requires --browser-mcp on Linux")
		return exitUsage
	}
	if flags.browserMCPPeerOutside && flags.browserMCPProfile == "" {
		fmt.Fprintln(stderr, "gormlin: --browser-mcp-peer-outside requires --browser-mcp-profile")
		return exitUsage
	}
	if flags.browserMCP && (!flags.noWindow || flags.dumpTranscript || flags.showVersion || flags.debugList ||
		flags.defaultBrowser != "" || flags.adoptProfileFrom != "") {
		fmt.Fprintln(stderr, "gormlin: --browser-mcp requires --no-window and cannot be combined with --dump-transcript, --version, --debug-list, --default-browser or --adopt-profile-from")
		return exitUsage
	}
	if flags.showVersion {
		fmt.Fprintf(stdout, "gormlin version %s\n", version)
		return exitOK
	}
	if flags.debugList {
		fmt.Fprintln(stdout, diag.RenderDebugList(registryNames()))
		return exitOK
	}
	if flags.restartRunning && (flags.noWindow || flags.dumpTranscript || flags.adoptProfileFrom != "" || notificationLaunch || linkLaunch || linkTooLong) {
		fmt.Fprintln(stderr, "gormlin: --restart-running requires an ordinary windowed launch for an existing profile")
		return exitUsage
	}
	if flags.restartRunning && gate.EngineMissing {
		fmt.Fprintln(stderr, "gormlin: --restart-running requires a usable browser engine in the replacement build")
		return exitFailure
	}
	if flags.noActivationRegistration && runtime.GOOS != "windows" {
		fmt.Fprintln(stderr, "gormlin: --no-activation-registration is available only on Windows")
		return exitUsage
	}
	if err := validateProviderFlags(flags); err != nil {
		fmt.Fprintf(stderr, "gormlin: %v\n", err)
		return exitUsage
	}
	// Same discipline as --debug: an unregistered family name is rejected with
	// the valid set, and a malformed face address never reaches a listener.
	if err := validateToolFaceFlags(flags); err != nil {
		fmt.Fprintf(stderr, "gormlin: %v\n", err)
		return exitUsage
	}
	if err := applyBrowserKeychainFlag(flags); err != nil {
		fmt.Fprintf(stderr, "gormlin: %v\n", err)
		return exitUsage
	}
	if err := applyNetLogFlag(flags); err != nil {
		fmt.Fprintf(stderr, "gormlin: %v\n", err)
		return exitUsage
	}
	if flags.autorunStage != "" && flags.autorunStage != "browser" {
		fmt.Fprintf(stderr, "gormlin: unknown --autorun-stage %q (valid: browser)\n", flags.autorunStage)
		return exitUsage
	}
	if seconds, err := parseHeapProfileSeconds(flags.heapProfileAt); err != nil {
		fmt.Fprintf(stderr, "gormlin: %v\n", err)
		return exitUsage
	} else {
		flags.heapProfileSeconds = seconds
	}
	if flags.logLevelSet {
		level, err := diag.ParseLevel(flags.logLevel)
		if err != nil {
			fmt.Fprintf(stderr, "gormlin: --log-level: %v\n", err)
			return exitUsage
		}
		flags.logLevel = diag.LevelName(level)
	}
	if flags.debugSet {
		mods, err := diag.ParseDebugFlag(flags.debug, registryNames())
		if err != nil {
			// *diag.UsageError for a malformed value, *diag.UnknownModuleError
			// (listing every valid name) for an unregistered one.
			fmt.Fprintf(stderr, "gormlin (%T): %v\n", err, err)
			return exitUsage
		}
		flags.debugModules = mods
	}
	if flags.browserMCP && browserFront != nil && !admittedEngine {
		return browserFront(args, flags.browserMCPProfile, flags.browserMCPPeerOutside, stdout, stderr)
	}
	// A gormlin: link chooses its profile in activation_profile.go, where the
	// profile the link names outranks this selector.
	if flags.dataRoot == "" && !notificationLaunch {
		home, err := os.UserHomeDir()
		if err != nil {
			fmt.Fprintf(stderr, "gormlin: resolve user home: %v\n", err)
			alertEarlyFailure("user-home", err, flags, stderr)
			return exitFailure
		}
		root, err := readPreferredProfileRoot(home)
		if err != nil {
			fmt.Fprintf(stderr, "gormlin: %v\n", err)
			alertEarlyFailure("profile-selector", err, flags, stderr)
			return exitFailure
		}
		if root != "" {
			flags.dataRoot = root
			flags.dataRootFromProfile = true
		}
	}

	if code, handled := runDefaultBrowserMode(flags, stdout, stderr); handled {
		return code
	}

	// A gormlin: URI in argv is an OS notification activation (activation.go).
	// Boot resolves its effective data identity before forwarding, without a
	// window, the homes, or a second host for one data root.
	if uri, present := activationArgument(fs.Args()); present {
		flags.activationURI = uri
	} else if payload, present, tooLong := openTargetArgument(fs.Args()); present {
		// The OS handed this process a link or HTML file because Gormlin is the
		// browser. It travels the same single-instance route to the running host.
		flags.activationURI = payload
	} else if tooLong {
		fmt.Fprintln(stderr, "gormlin: refused an address too long to forward (url_too_long)")
		return exitUsage
	}

	return boot(flags, stdout, stderr, gate, gateErr)
}
