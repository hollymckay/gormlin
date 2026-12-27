package main

// main_flags.go covers command flags.

import "github.com/jeffpierce/gormlin/internal/assets"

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
	browserMCPTextRoot         string
	browserMCPProfile          string
	browserMCPPeerOutside      bool
	browserMCP                 bool // --browser-mcp: serve only the browser tool on stdio (browser_mcp.go)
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
