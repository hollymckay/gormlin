package main

import (
	"errors"
	"fmt"
	"os"
	"strings"

	cef "github.com/jeffpierce/gormlin/internal/browser/cef"
)

// A CEF child (renderer, GPU or utility helper) is this executable re-run by
// the engine. Once the process gate has classified a process as one, every way
// its bootstrap can fail must end the process: falling through into ordinary
// startup would run a second Gormlin app inside a helper. The gate classifies
// first (isCEFChildProcess, per platform) and calls this at each failure point.
// Linux children normally start, and fail, before Go does: shim_child_entry_linux.c
// writes the same receipt and status. Only its static TLS retry gets here.
//
// The receipt goes to stderr and to the --log-file the engine handed the child
// (cef.log), because a Finder-launched app keeps no stderr. The shape matches
// the helper's own CEF_SANDBOX lines (shim_core_darwin.c init_helper_sandbox),
// and the exit status is cef.HelperExitBootstrapFailed, which the host's
// cef.renderer.terminated receipt names as exit_cause=helper_bootstrap_failed.
func exitFailedCEFChild(stage string, err error) *int {
	code, cause := cefChildFailure(err)
	detail := "unknown"
	if err != nil {
		detail = strings.NewReplacer("\r", " ", "\n", " ").Replace(err.Error())
	}
	line := fmt.Sprintf("CEF_SANDBOX|child|outcome=refused|cause=%s|stage=%s|pid=%d|error=%s\n",
		cause, stage, os.Getpid(), detail)
	fmt.Fprint(os.Stderr, line)
	if path := cefChildLogFile(os.Args[1:]); path != "" && !decimalHandle(path) {
		file, openErr := os.OpenFile(path, os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0o600)
		if openErr != nil {
			fmt.Fprintf(os.Stderr, "CEF_SANDBOX|child|log_unavailable|path=%s|error=%v\n", path, openErr)
		} else {
			if _, writeErr := file.WriteString(line); writeErr != nil {
				fmt.Fprintf(os.Stderr, "CEF_SANDBOX|child|log_unavailable|path=%s|error=%v\n", path, writeErr)
			}
			_ = file.Close()
		}
	}
	return &code
}

// A numeric Windows logging switch can name an inherited handle, not a path.
func decimalHandle(value string) bool {
	if value == "" {
		return false
	}
	for _, c := range value {
		if c < '0' || c > '9' {
			return false
		}
	}
	return true
}

func cefChildFailure(err error) (int, string) {
	if errors.Is(err, cef.ErrSandboxHandoffRefused) {
		return cef.HelperExitSandboxRefused, "child_sandbox_refused"
	}
	return cef.HelperExitBootstrapFailed, "child_bootstrap_failed"
}

// cefChildLogFile returns the engine's --log-file value, or "".
func cefChildLogFile(args []string) string {
	for _, arg := range args {
		if value, ok := strings.CutPrefix(arg, "--log-file="); ok {
			return value
		}
	}
	return ""
}

// hasCEFTypeSwitch reports a non-empty --type= switch: how the engine marks
// every child it starts.
func hasCEFTypeSwitch(args []string) bool {
	for _, arg := range args {
		if strings.HasPrefix(arg, "--type=") && len(arg) > len("--type=") {
			return true
		}
	}
	return false
}
