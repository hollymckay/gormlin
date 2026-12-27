package main

import (
	"log/slog"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/jeffpierce/gormlin/internal/diag"
	"github.com/jeffpierce/gormlin/internal/singleinstance"
)

// openDispatchKeys are copied from the previous session's unmatched
// "browser input dispatching" receipt, plus every preflight.* key. All were
// validated scalars when written; nothing else from that record is repeated.
var openDispatchKeys = []string{"dispatch_id", "action", "native_unit", "handle", "target_bound", "target_id",
	"target_generation", "operation_id", "tool_call_id", "direction", "amount", "x", "y", "dx", "dy"}

// reportPreviousSession runs in the background after the window is up
// (boot_previous_background.go), over the old log tail read once. It
// summarizes the newest earlier session in the bounded log tail and, when that
// session's records stop inside an input dispatch, names the dispatch: the
// one receipt written (and flushed) before a native call that killed the app.
// owner is true when this boot holds the profile's window instance lock. Only
// then is the newest earlier window session known to have ended, so only then
// does a missing shutdown receipt become a WARN; any other session may still
// be running (headless launches share the log and take no lock). On macOS and
// Windows it also reports OS crash reports newer than that session's boot.
// How that session ended for the boot goal sweep is not decided here: the exit
// marker answers it before anything is read (exit_marker.go), so this scan is
// evidence for the operator only.
func reportPreviousSession(log *slog.Logger, path string, cutoff previousCutoff, owner, crashReported bool, sessions diag.PreviousSessions) {
	if sessions.Newest == nil {
		log.Info("previous session evidence", "module", "cli", "receipt", true, "found", false, "path", path,
			"scan_cutoff", evidenceStamp(cutoff.at), "scan_cutoff_source", cutoff.source)
		return
	}
	prev := *sessions.Newest
	windowID := ""
	if sessions.Window != nil {
		windowID = sessions.Window.SessionID
	}
	log.Info("previous session evidence", "module", "cli", "receipt", true, "found", true,
		"previous_session_id", prev.SessionID, "previous_clean_exit", prev.CleanExit,
		"previous_ended_by", endedBy(prev.EndedBy), "previous_restart_requested", prev.RestartRequested,
		"scan_cutoff", evidenceStamp(cutoff.at), "scan_cutoff_source", cutoff.source, "previous_window_session", prev.Window,
		"previous_main_pid", prev.MainPID, "previous_window_session_id", windowID, "window_owner", owner,
		"previous_boot_observed", prev.BootObserved, "previous_first_record_at", evidenceStamp(prev.FirstRecordAt),
		"previous_last_record_at", evidenceStamp(prev.LastRecordAt), "previous_last_message", prev.LastMessage,
		"previous_records_scanned", prev.Records, "previous_open_input_dispatches", prev.OpenDispatches)
	subject, ended := prev, false
	if owner && sessions.Window != nil {
		subject, ended = *sessions.Window, true
	}
	reportUncleanExit(log, subject, ended, owner, crashReported)
	reportOpenDispatch(log, subject, ended)
	since := subject.FirstRecordAt
	if since.IsZero() {
		since = subject.LastRecordAt
	}
	reportPreviousCrashReports(log, since, subject.MainPID)
}

// reportUncleanExit: unless a crash trace explains it, records that stop without a shutdown, boot-failed or
// boot-cancelled receipt mean a crash, a force quit, a kill, or power loss,
// but only for a session known to have ended. WARN so the operator sees it in
// Diagnostics, not only in the file.
func reportUncleanExit(log *slog.Logger, subject diag.PreviousSession, ended, owner, crashReported bool) {
	if subject.CleanExit {
		return
	}
	if crashReported && ended {
		// The "previous session crashed" receipt already names cause and file.
		log.Info("previous session records stop without a shutdown receipt", "module", "cli", "receipt", true,
			"previous_session_id", subject.SessionID, "explained_by", "previous session crashed")
		return
	}
	if !ended {
		reason := "this_launch_does_not_own_the_window_instance"
		if owner {
			reason = "previous_session_is_not_a_window_session"
		}
		log.Info("previous session records stop without a shutdown receipt", "module", "cli", "receipt", true,
			"previous_session_id", subject.SessionID, "previous_window_session", subject.Window,
			"previous_last_record_at", evidenceStamp(subject.LastRecordAt), "may_still_be_running", true,
			"reason", reason)
		return
	}
	log.Warn("previous session ended without a clean shutdown", "effect", "previous_session_may_have_crashed_or_been_killed", "module", "cli", "receipt", true,
		"cause", "records_stop_without_shutdown", "previous_session_id", subject.SessionID,
		"previous_main_pid", pidText(subject.MainPID),
		"previous_first_record_at", evidenceStamp(subject.FirstRecordAt),
		"previous_last_record_at", evidenceStamp(subject.LastRecordAt), "previous_last_message", subject.LastMessage,
		"evidence", "a Go runtime crash appears as 'previous session crashed'; a native crash of the main process as 'previous crash report' on macOS and Windows")
}

func reportOpenDispatch(log *slog.Logger, subject diag.PreviousSession, ended bool) {
	open := subject.LastOpenDispatch
	if open == nil {
		return
	}
	message := "previous session ended during browser input dispatch"
	if subject.CleanExit {
		message = "previous session browser input dispatch never completed"
	}
	// String values throughout so the WARN ring (strings only) keeps them.
	args := []any{"module", "browser", "receipt", true, "previous_session_id", subject.SessionID,
		"previous_clean_exit", strconv.FormatBool(subject.CleanExit), "dispatching_at", evidenceStamp(open.At),
		"previous_last_record_at", evidenceStamp(subject.LastRecordAt),
		"open_dispatches", strconv.Itoa(subject.OpenDispatches)}
	for _, key := range openDispatchKeys {
		if value, ok := open.Attrs[key]; ok {
			args = append(args, key, value)
		}
	}
	preflight := make([]string, 0, 12)
	for key := range open.Attrs {
		if strings.HasPrefix(key, "preflight.") {
			preflight = append(preflight, key)
		}
	}
	sort.Strings(preflight)
	for _, key := range preflight {
		args = append(args, key, open.Attrs[key])
	}
	if !ended && !subject.CleanExit {
		// The session may still be mid-dispatch right now.
		log.Info(message, append(args, "may_still_be_running", "true")...)
		return
	}
	log.Warn(message, append(args, "effect", "previous_session_may_have_crashed_or_been_killed")...)
}

// reportStaleInstanceSocket repeats, through the file-backed logger, what the
// single-instance claim saw before the log file existed. A Finder or Dock
// launch discards stderr, so this is the record that reaches the log file.
func reportStaleInstanceSocket(log *slog.Logger, instance *singleinstance.Holder) {
	if !instance.StaleSocketRemoved() {
		return
	}
	log.Info("single instance stale socket removed", "module", "singleinstance", "receipt", true,
		"pipe", instance.Names().Pipe, "cause", "previous_owner_exited_without_release",
		"meaning", "the previous Gormlin for this profile ended without releasing it: a crash, a kill, a force quit, or a quit that gave the browser engine up; the exit marker says which")
}

func endedBy(value string) string {
	if value == "" {
		return "records_stop_without_shutdown"
	}
	return value
}

func evidenceStamp(t time.Time) string {
	if t.IsZero() {
		return "unavailable"
	}
	return t.UTC().Format(time.RFC3339Nano)
}

func pidText(pid int) string {
	if pid <= 0 {
		return "unavailable"
	}
	return strconv.Itoa(pid)
}
