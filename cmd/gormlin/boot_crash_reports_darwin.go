//go:build darwin

package main

import (
	"log/slog"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/jeffpierce/gormlin/internal/diag"
)

// maxBootCrashReports bounds how many reports one boot repeats.
const maxBootCrashReports = 3

// reportPreviousCrashReports emits one WARN receipt per gormlin-*.ips report
// macOS wrote after the previous session booted: exception type and signal,
// the crashed thread's name/queue, and its top frames as image+offset (enough
// to symbolize against the matching dSYM). Nothing else leaves the report.
// Helper processes write reports under their own names ("gormlin Helper
// (Renderer)-…") and are not matched, so the main pid is not needed here.
func reportPreviousCrashReports(log *slog.Logger, since time.Time, _ int) {
	if since.IsZero() {
		log.Info("crash report scan skipped", "module", "cli", "receipt", true, "reason", "previous_boot_time_unavailable")
		return
	}
	home, err := os.UserHomeDir()
	if err != nil {
		log.Warn("crash report scan failed", "module", "cli", "receipt", true, "cause", err.Error())
		return
	}
	dir := filepath.Join(home, "Library", "Logs", "DiagnosticReports")
	reports, omitted, err := diag.FindCrashReports(dir, "gormlin", since, maxBootCrashReports)
	if err != nil {
		log.Warn("crash report scan failed", "module", "cli", "receipt", true, "dir", dir, "cause", err.Error())
		return
	}
	for _, report := range reports {
		if report.Err != nil {
			log.Warn("previous crash report unreadable", "effect", "that_crash_report_is_not_summarized", "module", "cli", "receipt", true,
				"file", report.File, "modified", evidenceStamp(report.Modified), "cause", report.Err.Error())
			continue
		}
		log.Warn("previous crash report", "effect", "previous_session_crashed_see_report", "cause", "previous_session_crashed", "module", "cli", "receipt", true,
			"file", report.File, "modified", evidenceStamp(report.Modified),
			"exception_type", report.ExceptionType, "signal", report.Signal,
			"crashed_thread", strconv.Itoa(report.CrashedThread), "crashed_thread_name", report.ThreadName,
			"crashed_thread_queue", report.ThreadQueue, "top_frames", strings.Join(report.Frames, "; "),
			diag.PersonCan, "Send this crash report if you can: "+report.File+". Gormlin closed unexpectedly last time.")
	}
	log.Info("crash report scan", "module", "cli", "receipt", true, "dir", dir, "since", evidenceStamp(since),
		"reports", len(reports), "omitted_older", omitted)
}
