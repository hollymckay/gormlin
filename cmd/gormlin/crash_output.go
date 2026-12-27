package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"runtime/debug"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/jeffpierce/gormlin/internal/assets"
	"github.com/jeffpierce/gormlin/internal/diag"
)

// The Go runtime writes an unrecovered panic or a fatal error (a concurrent
// map write, an out-of-memory throw) to stderr and exits with code 2. A
// Finder, Dock or Explorer launch discards stderr, and the exit raises no
// signal, so no OS crash report exists either: the window simply vanishes.
// crash-output.txt is the durable copy. debug.SetCrashOutput duplicates the
// runtime's fatal output into it, and on Windows the stderr handle itself is
// pointed at it because exception traces bypass SetCrashOutput; the next launch harvests anything written
// after the header, archives it, and reports it as a WARN receipt that also
// reaches Admin > Diagnostics.
const (
	crashOutputName     = "crash-output.txt"
	crashArchivePrefix  = "crash-"
	crashArchiveKeep    = 5
	crashHeaderPrefix   = "# gormlin crash output"
	crashHarvestMaxRead = 256 << 10
)

// armCrashOutput runs once per window boot, after the single-instance claim,
// so no other process for this data root owns the file. Headless writers also
// own their root, but crash capture/recovery remains window-scoped.
// It returns true when it reported a previous session's crash trace.
func armCrashOutput(log *slog.Logger, logsDir, sessionID string, windowRecoveryOwner bool) bool {
	path := filepath.Join(logsDir, crashOutputName)
	if !windowRecoveryOwner {
		log.Info("boot receipt", "module", "cli", "receipt", true, "stage", "crash-output",
			"armed", false, "reason", "not_window_recovery_owner", "path", path)
		return false
	}
	reported, kept := harvestCrashOutput(log, logsDir, path)
	if !kept {
		// The previous file could not be read, or its crash could be neither
		// archived nor copied; the receipt above cites this file, and
		// truncating it would destroy that evidence.
		log.Warn("crash output unavailable", "module", "cli", "receipt", true, "stage", "crash-output",
			"path", path, "cause", "previous_crash_output_kept_unarchived",
			"effect", "a Go runtime crash in this session is recorded only on stderr")
		return reported
	}
	file, err := os.OpenFile(path, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		log.Warn("crash output unavailable", "module", "cli", "receipt", true, "stage", "crash-output",
			"path", path, "cause", err.Error(),
			"effect", "a Go runtime crash in this session is recorded only on stderr")
		return reported
	}
	header := fmt.Sprintf("%s session_id=%s pid=%d version=%s started=%s\n", crashHeaderPrefix,
		sessionID, os.Getpid(), assets.BuildVersion, time.Now().UTC().Format(time.RFC3339Nano))
	redirected := false
	if _, err = io.WriteString(file, header); err == nil {
		// Where the stderr handle is redirected the runtime writes every fatal
		// print there, so SetCrashOutput would duplicate panics.
		if redirected, err = redirectRuntimeStderr(file); err == nil && !redirected {
			err = debug.SetCrashOutput(file, debug.CrashOptions{})
		}
	}
	if !redirected {
		defer file.Close()
	}
	if err != nil {
		log.Warn("crash output unavailable", "module", "cli", "receipt", true, "stage", "crash-output",
			"path", path, "cause", err.Error(),
			"effect", "a Go runtime crash in this session is recorded only on stderr")
		return reported
	}
	// Every goroutine, not only the one that failed: the cause of a fatal
	// map write or deadlock is usually the other goroutine.
	debug.SetTraceback("all")
	log.Info("boot receipt", "module", "cli", "receipt", true, "stage", "crash-output",
		"armed", true, "path", path, "traceback", "all", "stderr_redirected", redirected)
	return reported
}

// harvestCrashOutput reports and archives a previous process's runtime crash.
// A header-only file is the normal case: that process wrote nothing fatal. On
// Windows Chromium's log lines share the file, so the whole file is scanned
// for the runtime trace. It reports whether it logged a crash; kept is false
// when crash-output.txt could not be read or still holds the only copy of a
// reported crash, so the caller must not truncate it.
func harvestCrashOutput(log *slog.Logger, logsDir, path string) (reported, kept bool) {
	data, err := readCrashTrace(path, crashHarvestMaxRead)
	if errors.Is(err, os.ErrNotExist) {
		return false, true
	}
	if err != nil {
		log.Error("previous crash output unreadable", "effect", "previous_crash_not_analyzed", "module", "cli", "receipt", true,
			"path", path, "cause", err.Error())
		return false, false
	}
	summary := summarizeCrashOutput(data)
	if !summary.crashed {
		return false, true
	}
	archived := filepath.Join(logsDir, crashArchivePrefix+time.Now().UTC().Format("20060102-150405")+
		"-"+shortID(summary.sessionID)+".txt")
	kept = true
	if err = os.Rename(path, archived); err != nil {
		// Windows refuses a rename while another process (an editor, a
		// scanner) has the file open; a copy usually still works.
		copyErr := copyCrashFile(path, archived)
		// Evidence still copied: archival degraded (WARN). Neither rename nor copy worked: a durable write failed (ERROR).
		level := slog.LevelWarn
		if copyErr != nil {
			level = slog.LevelError
		}
		log.Log(context.Background(), level, "previous crash output could not be archived by rename", "effect", "previous_crash_output_kept_unarchived", "module", "cli", "receipt", true,
			"path", path, "archive", archived, "cause", err.Error(), "copied", copyErr == nil,
			"copy_cause", errorText(copyErr))
		if copyErr != nil {
			archived, kept = path, false
		}
	}
	pruneCrashArchives(log, logsDir)
	log.Warn("previous session crashed", "effect", "previous_session_crashed", "module", "cli", "receipt", true,
		"cause", "go_runtime_"+summary.kind, "crash_kind", summary.kind,
		"crash_message", summary.message, "crash_goroutine", summary.goroutine,
		"crash_frame", summary.frame, "crash_location", summary.location,
		"previous_session_id", summary.sessionID, "previous_pid", summary.pid,
		"previous_version", summary.version, "previous_started", summary.started,
		"crash_file", archived, "crash_bytes", strconv.Itoa(summary.bytes),
		"crash_head", summary.head,
		diag.PersonCan, "Send the crash report if you can: "+archived+". Gormlin closed unexpectedly last time.")
	return true, kept
}

// copyCrashFile copies the whole file, not only the harvested head, so a
// large traceback=all dump survives intact. A partial copy is removed.
func copyCrashFile(from, to string) error {
	src, err := os.Open(from)
	if err != nil {
		return err
	}
	defer src.Close()
	dst, err := os.OpenFile(to, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	_, err = io.Copy(dst, src)
	if closeErr := dst.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		_ = os.Remove(to)
	}
	return err
}

func errorText(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

// crashLineMax bounds one line held for the summary; the rest of a longer
// line stays in the file and its archive.
const crashLineMax = 64 << 10

// readCrashTrace returns the header line and up to limit bytes from the first
// Go runtime trace line on. Lines before the trace are read and dropped, so a
// trace written after any amount of Chromium log output is still found.
func readCrashTrace(path string, limit int) (string, error) {
	file, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer file.Close()
	reader := bufio.NewReader(file)
	var out strings.Builder
	first, inTrace := true, false
	for out.Len() < limit {
		line, err := readCrashLine(reader, crashLineMax)
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return "", err
		}
		header := first && strings.HasPrefix(line, crashHeaderPrefix)
		first = false
		if !header && !inTrace {
			inTrace = runtimeTraceLine(line)
		}
		if header || inTrace {
			out.WriteString(line)
			out.WriteByte('\n')
		}
	}
	return out.String(), nil
}

// readCrashLine reads one line without its line end, keeping at most keep
// bytes of it and consuming the rest.
func readCrashLine(reader *bufio.Reader, keep int) (string, error) {
	var line []byte
	for {
		chunk, more, err := reader.ReadLine()
		if err != nil {
			return string(line), err
		}
		if room := keep - len(line); room > 0 {
			line = append(line, chunk[:min(len(chunk), room)]...)
		}
		if !more {
			return string(line), nil
		}
	}
}

func shortID(id string) string {
	if id == "" {
		return "unavailable"
	}
	if len(id) > 8 {
		return id[:8]
	}
	return id
}

// pruneCrashArchives keeps the newest crashArchiveKeep archives. Names carry
// a UTC stamp, so lexical order is age order.
func pruneCrashArchives(log *slog.Logger, logsDir string) {
	entries, err := os.ReadDir(logsDir)
	if err != nil {
		log.Warn("crash archive prune failed", "module", "cli", "path", logsDir, "cause", err.Error(),
			"effect", "older crash archives are kept until a later boot can list the logs directory")
		return
	}
	var names []string
	for _, entry := range entries {
		name := entry.Name()
		if name != crashOutputName && !entry.IsDir() && strings.HasPrefix(name, crashArchivePrefix) && strings.HasSuffix(name, ".txt") {
			names = append(names, name)
		}
	}
	sort.Strings(names)
	for len(names) > crashArchiveKeep {
		old := filepath.Join(logsDir, names[0])
		if err := os.Remove(old); err != nil {
			log.Warn("crash archive prune failed", "module", "cli", "path", old, "cause", err.Error())
		}
		names = names[1:]
	}
}
