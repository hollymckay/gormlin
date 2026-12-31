package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"runtime"

	"github.com/jeffpierce/gormlin/internal/assets"
	"github.com/jeffpierce/gormlin/internal/diag"
	"github.com/jeffpierce/gormlin/internal/seam"
)

// CLI and window identity use the same linker-supplied packaged version.
var version = assets.BuildVersion

// Exit codes: 0 success, 1 boot or shutdown failure with the typed cause on
// stderr, 2 command-line misuse (usage error or unknown debug module).
const (
	exitOK      = 0
	exitFailure = 1
	exitUsage   = 2
)

type cliFlags struct {
	prepareJobRecovery         bool
	remoteListen               string
	codexExecutable            string
	dataRoot                   string
	bootDataRoot               string // resolved identity for boot failure readback
	adoptProfileFrom           string
	browserMockKeychain        bool
	netLog                     string
	dataRootFromProfile        bool
	debug                      string
	debugSet                   bool
	logLevel                   string // --log-level: trace, debug, info, warn or error
	logLevelSet                bool
	debugList                  bool
	defaultBrowser             string
	showVersion                bool
	dumpTranscript             bool
	noWindow                   bool
	restartRunning             bool
	noActivationRegistration   bool
	autorunStage               string
	exitAfterSeconds           int
	dumpGoroutinesAfterSeconds int
	cpuProfileAfterSeconds     int
	cpuProfileSet              bool // --cpu-profile-after-seconds was given; only then is a profile armed
	cpuProfileSeconds          int
	heapProfileAt              string // --heap-profile-at-seconds as typed
	heapProfileSeconds         []int  // parsed from heapProfileAt by run()
	heapProfileThresholdMiB    uint64
	cpuProfileThresholdCores   float64
	// The Palace tool face's operational-mode flags (toolface.go). They seed
	// the face selection `palace.tool_face` will own; every receipt records
	// launch-flag as its source rather than claiming a stored value.
	toolFace         string
	toolFaceFamilies string
	toolFaceLabel    string
	toolFaceHook     bool
	// toolFaceRole is the standing agent whose tools the flag face serves; it
	// has no default. toolFaceRemote lets the flag face bind off loopback.
	toolFaceRole   string
	toolFaceRemote bool
	// debugModules is the validated ParseDebugFlag result for the boot path.
	debugModules []string
	// activationURI is a gormlin: notification activation this process must
	// resolve itself, because no running host owned the data root when it was
	// handed one. It is set by run(), never by a flag.
	activationURI string
	// linkProfileSource is why a gormlin: link opened its profile
	// (activation_profile.go); empty for any other launch.
	linkProfileSource string
	// testDecisionDigest replaces the decision model's pinned digest; test
	// and witness use only (provider_flags.go).
	testDecisionDigest string
}

func main() { os.Exit(runMain()) }

// The standalone entry and the Windows CEF bootstrap callback share the
// same route. Return to bootstrap.exe rather than calling ExitProcess from
// its DLL: CEF still has native post-return cleanup to perform.
func runMain() int {
	markProcessStart()
	stdout, stderr := launchConsoleWriters()
	if earlyVersion(os.Args[1:], stdout) {
		return exitOK
	}
	gate, gateErr, childExit := runCEFProcessGate()
	if childExit != nil {
		return *childExit
	}
	applyProcessAppIdentity()
	return runOnPlatform(os.Args[1:], stdout, stderr, gate, gateErr)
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

	if flags.showVersion {
		fmt.Fprintf(stdout, "gormlin version %s\n", version)
		return exitOK
	}
	if flags.debugList {
		fmt.Fprintln(stdout, diag.RenderDebugList(registryNames()))
		return exitOK
	}
	if flags.prepareJobRecovery {
		if !recoveryFlagsOnly(fs) {
			fmt.Fprintln(stderr, "gormlin: use --prepare-job-recovery [--data-root PATH] alone")
			return exitUsage
		}
		flags.noWindow = true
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
