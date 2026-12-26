//go:build darwin && cgo

package computeruse

/*
#include "permissions_mac.h"
*/
import "C"

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/jeffpierce/gormlin/internal/procspawn"
)

const (
	permissionPollEvery = 2 * time.Second
	// permissionPollLimit bounds the watch of an open permissions window: 900 polls, 30 minutes.
	permissionPollLimit = 900
	permissionReadLimit = 10 * time.Second
)

// OSPermissions reports the permission bits this process holds; listScreenRecording also makes
// macOS list Gormlin under Screen Recording, which can bring up the system's own prompt.
func OSPermissions(listScreenRecording bool) int {
	if listScreenRecording {
		return int(C.cu_mac_permissions(1))
	}
	return int(C.cu_mac_permissions(0))
}

// ResetStaleOSPermissions runs once at launch and shows nothing: it reads what this build holds
// and clears the rows an earlier build left behind.
func ResetStaleOSPermissions(log *slog.Logger) {
	if _, granted, ok := readPermissions(log, "launch"); ok && granted != permAll {
		resetMissingPermissions(log, granted)
	}
}

// RequestOSPermissions runs when computer use is first needed. When a permission it needs is
// missing and the person has not said "Not now" before, it opens Gormlin's permissions window and
// keeps the rows current until every one is granted, the person closes the window, or the poll
// limit is reached.
func RequestOSPermissions(log *slog.Logger, answer PermissionAnswer) {
	exe, granted, ok := readPermissions(log, "computer use needed")
	if !ok || granted == permAll {
		return
	}
	if answer.Declined() {
		log.Info("computer use permissions window not shown", "module", "computer", "receipt", true, "cause", "the person chose Not now before")
		return
	}
	log.Info("computer use permissions window shown", "module", "computer", "receipt", true)
	C.cu_mac_permission_window_show(C.int(granted))
	for poll := 0; poll < permissionPollLimit; poll++ {
		if !permissionWindowStays(permissionPollEvery) {
			if C.cu_mac_permission_later() != 0 {
				answer.Decline()
			}
			log.Info("computer use permissions window closed by the operator", "module", "computer", "receipt", true)
			return
		}
		args := []string{PermissionsFlag}
		if C.cu_mac_permission_screen_asked() != 0 {
			args = append(args, ListScreenRecording)
		}
		next, err := freshPermissions(exe, args...)
		if err != nil {
			log.Warn("computer use permissions not re-read", "module", "computer", "cause", err.Error())
			continue
		}
		if next == granted {
			continue
		}
		granted = next
		logPermissions(log, "changed", granted)
		C.cu_mac_permission_window_update(C.int(granted))
		if granted == permAll {
			time.Sleep(3 * time.Second) // leave "All three are on" readable before the window goes
			C.cu_mac_permission_window_close()
			return
		}
	}
	log.Warn("computer use permissions window closed: poll limit reached", "module", "computer", "polls", permissionPollLimit)
	C.cu_mac_permission_window_close()
}

// permissionWindowStays waits for one poll and reports whether the window is still open. A
// closed window ends the wait at once, so "Not now" is saved even when the app is quit next.
func permissionWindowStays(wait time.Duration) bool {
	for end := time.Now().Add(wait); time.Now().Before(end); time.Sleep(50 * time.Millisecond) {
		if C.cu_mac_permission_window_open() == 0 {
			return false
		}
	}
	return true
}

func readPermissions(log *slog.Logger, when string) (exe string, granted int, ok bool) {
	exe, err := os.Executable()
	if err == nil {
		granted, err = freshPermissions(exe, PermissionsFlag)
	}
	if err != nil {
		log.Warn("computer use permissions not checked", "module", "computer", "when", when, "cause", err.Error())
		return "", 0, false
	}
	logPermissions(log, when, granted)
	return exe, granted, true
}
func freshPermissions(exe string, args ...string) (int, error) {
	ctx, cancel := context.WithTimeout(context.Background(), permissionReadLimit)
	defer cancel()
	out, err := procspawn.CommandContext(ctx, exe, args...).Output()
	if err != nil {
		return 0, fmt.Errorf("permissions helper: %w", err)
	}
	granted, err := strconv.Atoi(strings.TrimSpace(string(out)))
	if err != nil || granted < 0 || granted > permAll {
		return 0, fmt.Errorf("permissions helper printed %q", strings.TrimSpace(string(out)))
	}
	return granted, nil
}

func logPermissions(log *slog.Logger, when string, granted int) {
	log.Info("computer use permissions", "module", "computer", "receipt", true, "when", when,
		"screen_recording", granted&PermScreenRecording != 0, "accessibility", granted&PermAccessibility != 0,
		"input_monitoring", granted&PermInputMonitoring != 0)
}
