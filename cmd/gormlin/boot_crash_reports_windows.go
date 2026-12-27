//go:build windows

package main

import (
	"context"
	"encoding/xml"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/jeffpierce/gormlin/internal/diag"
)

// maxBootCrashReports bounds how many reports one boot repeats.
const maxBootCrashReports = 3

const crashReportQueryTimeout = 3 * time.Second

// reportPreviousCrashReports repeats Windows Error Reporting's record of a
// native crash of this executable (Application log, "Application Error"
// event 1000) written after the previous session booted: exception code,
// faulting module, offset and process id. CEF's renderer, GPU and utility
// subprocesses, and other profiles' instances, run this same executable, so
// only a report whose process id is the previous session's main pid is a
// "previous crash report"; the rest are named as helper or other-instance
// crashes at INFO and never implied to have ended the previous session. A Go
// runtime crash is reported separately from crash-output.txt. The query runs
// off the boot path.
func reportPreviousCrashReports(log *slog.Logger, since time.Time, mainPID int) {
	if since.IsZero() {
		log.Info("crash report scan skipped", "module", "cli", "receipt", true, "reason", "previous_boot_time_unavailable")
		return
	}
	exe, err := os.Executable()
	if err != nil {
		log.Warn("crash report scan failed", "module", "cli", "receipt", true, "cause", err.Error())
		return
	}
	go scanWindowsErrorReports(log, exe, since, mainPID)
}

type werEvents struct {
	Events []struct {
		System struct {
			TimeCreated struct {
				SystemTime string `xml:"SystemTime,attr"`
			} `xml:"TimeCreated"`
		} `xml:"System"`
		Data []struct {
			Name  string `xml:"Name,attr"`
			Value string `xml:",chardata"`
		} `xml:"EventData>Data"`
	} `xml:"Event"`
}

func scanWindowsErrorReports(log *slog.Logger, exe string, since time.Time, mainPID int) {
	ctx, cancel := context.WithTimeout(context.Background(), crashReportQueryTimeout)
	defer cancel()
	query := fmt.Sprintf("*[System[Provider[@Name='Application Error'] and (EventID=1000) and TimeCreated[@SystemTime>='%s']]]",
		since.UTC().Format("2006-01-02T15:04:05.000Z"))
	cmd := exec.CommandContext(ctx, "wevtutil", "qe", "Application", "/q:"+query, "/f:xml", "/c:20", "/rd:true")
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: 0x08000000} // CREATE_NO_WINDOW
	out, err := cmd.Output()
	if err != nil {
		log.Warn("crash report scan failed", "effect", "os_crash_reports_not_attached_to_diagnostics", "module", "cli", "receipt", true, "source", "windows_error_reporting",
			"cause", err.Error())
		return
	}
	var parsed werEvents
	if err = xml.Unmarshal([]byte("<Events>"+string(out)+"</Events>"), &parsed); err != nil {
		log.Warn("crash report scan failed", "effect", "os_crash_reports_not_attached_to_diagnostics", "module", "cli", "receipt", true, "source", "windows_error_reporting",
			"cause", "unparsed event XML: "+err.Error())
		return
	}
	reported, helpers := 0, 0
	for _, event := range parsed.Events {
		data := make(map[string]string, len(event.Data))
		for _, field := range event.Data {
			data[field.Name] = strings.TrimSpace(field.Value)
		}
		if !strings.EqualFold(data["AppPath"], exe) {
			continue
		}
		role := werProcessRole(data["ProcessId"], mainPID)
		args := []any{"module", "cli", "receipt", true, "source", "windows_error_reporting",
			"reported_at", event.System.TimeCreated.SystemTime, "exception_code", "0x" + data["ExceptionCode"],
			"faulting_module", data["ModuleName"], "module_version", data["ModuleVersion"],
			"fault_offset", "0x" + strings.TrimLeft(data["FaultingOffset"], "0"), "process_id", data["ProcessId"],
			"process_role", role, "previous_main_pid", pidText(mainPID), "report_id", data["IntegratorReportId"]}
		if role == "subprocess_or_other_instance" {
			if helpers == maxBootCrashReports {
				continue
			}
			helpers++
			log.Info("previous helper or other-instance crash report", append(args,
				"meaning", "a CEF renderer, GPU or utility process of this executable, or another profile's Gormlin, crashed; it did not end the previous session")...)
			continue
		}
		if reported == maxBootCrashReports {
			continue
		}
		reported++
		log.Warn("previous crash report", append(args, "effect", "previous_session_crashed_see_report", diag.PersonCan, crashNoFileSentence())...)
	}
	log.Info("crash report scan", "module", "cli", "receipt", true, "source", "windows_error_reporting",
		"since", evidenceStamp(since), "previous_main_pid", pidText(mainPID), "reports", reported,
		"helper_or_other_instance_reports", helpers)
}

// werProcessRole classifies a WER event's ProcessId ("0x997c") against the
// previous session's main pid. "unavailable" when that session recorded no pid
// (a log written before the diag-sinks receipt carried it).
func werProcessRole(processID string, mainPID int) string {
	if mainPID <= 0 {
		return "unavailable"
	}
	pid, err := strconv.ParseInt(processID, 0, 64)
	if err == nil && pid == int64(mainPID) {
		return "main"
	}
	return "subprocess_or_other_instance"
}
