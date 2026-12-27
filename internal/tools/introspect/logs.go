package introspect

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jeffpierce/gormlin/internal/diag"
	"github.com/jeffpierce/gormlin/internal/toolprogress"
	"github.com/jeffpierce/gormlin/internal/tools"
)

const (
	defaultLogLimit = 50
	maxLogLimit     = 500
	maxLogRunes     = 20000
)

func runLogs(ctx context.Context, req familyRequest, source LogSource) (_ tools.ToolResult, runErr error) {
	started := time.Now()
	mode := strings.ToLower(strings.TrimSpace(req.Mode))
	matched, truncated, redacted, filesTotal := 0, false, 0, 0
	var stats scanStats
	decision, cause := "rejected", "invalid_request"
	defer func() {
		exec := tools.ExecutionContextFrom(ctx)
		var attrs []any
		if stats.stoppedBy == stoppedByCancel || stats.stoppedBy == stoppedByDeadline {
			// A partial answer was returned; say why the scan stopped.
			decision, cause = "cancelled", "context_cancelled"
			if stats.stoppedBy == stoppedByDeadline {
				decision, cause = "partial", "deadline_exceeded"
			}
			if reason := context.Cause(ctx); reason != nil {
				safe, _ := diag.RedactText(reason.Error())
				attrs = append(attrs, "cancellation_cause", safe)
			}
		} else if errors.Is(runErr, context.Canceled) || errors.Is(runErr, context.DeadlineExceeded) {
			decision, cause = "cancelled", "context_cancelled"
			if errors.Is(runErr, context.DeadlineExceeded) {
				cause = "deadline_exceeded"
			}
			if reason := context.Cause(ctx); reason != nil {
				safe, _ := diag.RedactText(reason.Error())
				attrs = append(attrs, "cancellation_cause", safe)
			}
		} else if runErr != nil {
			safe, _ := diag.RedactText(runErr.Error())
			attrs = append(attrs, "error", safe)
		}
		attrs = append(attrs, "receipt", true, "module", "introspect", "operation_id", exec.OperationID,
			"tool_call_id", exec.ToolCallID, "decision", decision, "cause", cause, "mode", mode,
			"filter_length", utf8.RuneCountInString(req.Filter), "matches", matched, "truncated", truncated,
			"elapsed_ms", time.Since(started).Milliseconds(), "scan_files_opened", stats.opened,
			"scan_files_skipped", stats.skipped, "scan_files_unavailable", stats.unavailable, "scan_files_total", filesTotal,
			"scan_bytes_read", stats.bytes, "scan_lines_too_long", stats.oversized, "stopped_by", stats.stoppedBy, "redacted_lines", redacted)
		slog.InfoContext(ctx, "introspect.logs", attrs...)
	}()
	if mode != "where" && mode != "search" && mode != "tail" {
		return tools.ToolResult{}, fmt.Errorf("logs mode must be where, search, or tail")
	}
	limit, err := parseLogLimit(req.Limit)
	if err != nil {
		return tools.ToolResult{}, err
	}
	var window logWindow
	var filter lineMatcher
	if mode == "search" {
		window, err = parseLogWindow(req.Since, req.Until)
		if err != nil {
			return tools.ToolResult{}, err
		}
		if strings.TrimSpace(req.Filter) == "" {
			return tools.ToolResult{}, fmt.Errorf("logs search requires a text or regular expression filter")
		}
		if utf8.RuneCountInString(req.Filter) > 256 {
			return tools.ToolResult{}, fmt.Errorf("logs filter is limited to 256 characters")
		}
		if filter, err = compileLogFilter(req.Filter); err != nil {
			return tools.ToolResult{}, fmt.Errorf("logs filter must be a valid regular expression")
		}
	}
	if source == nil {
		cause = "source_unavailable"
		return tools.ToolResult{}, fmt.Errorf("Gormlin log location is unavailable")
	}
	if err := ctx.Err(); err != nil {
		return tools.ToolResult{}, err
	}
	info, err := source(ctx)
	if err != nil {
		cause = "source_failed"
		return tools.ToolResult{}, fmt.Errorf("read Gormlin log location: %w", err)
	}
	if err := ctx.Err(); err != nil {
		return tools.ToolResult{}, err
	}
	files, err := logFiles(info)
	if err != nil {
		cause = "source_invalid"
		return tools.ToolResult{}, err
	}
	filesTotal = len(files)
	progress := func(processed, total int, stats scanStats) {
		toolprogress.Report(ctx, fmt.Sprintf("Log files checked: %d of %d. Skipped: %d.", processed, total, stats.skipped))
	}
	var payload map[string]any
	switch mode {
	case "where":
		segmentLimit := 0
		if req.Limit != "" {
			segmentLimit = limit
		}
		payload, matched, err = renderLogWhere(ctx, info, files, segmentLimit)
	case "search":
		payload, stats, redacted, err = searchLogs(ctx, req, filter, files, limit, window, started, progress)
		matched = stats.matches
	case "tail":
		payload, stats, redacted, err = tailLogs(ctx, files, limit, started, progress)
		matched = stats.matches
	}
	if err != nil {
		cause = "read_failed"
		return tools.ToolResult{}, fmt.Errorf("read Gormlin logs: %w", err)
	}
	if mode != "where" {
		addScanNote(payload, stats)
		truncated = stats.stoppedBy != ""
	}
	body, wasTruncated, err := marshalCapped(payload, "segments", "lines")
	if err != nil {
		cause = "encode_failed"
		return tools.ToolResult{}, fmt.Errorf("encode Gormlin log response: %w", err)
	}
	truncated = truncated || wasTruncated
	if truncated {
		payload["truncated"] = true
		body, err = json.Marshal(payload)
		if err != nil {
			cause = "encode_failed"
			return tools.ToolResult{}, fmt.Errorf("encode truncated Gormlin log response: %w", err)
		}
	}
	decision, cause = "returned", "mode_"+mode
	return tools.ToolResult{Content: string(body)}, nil
}

func parseLogLimit(value json.Number) (int, error) {
	if value == "" {
		return defaultLogLimit, nil
	}
	limit, err := strconv.Atoi(string(value))
	if err != nil || limit < 1 || limit > maxLogLimit {
		return 0, fmt.Errorf("logs limit must be an integer from 1 through %d", maxLogLimit)
	}
	return limit, nil
}

func parseLogWindow(since, until string) (logWindow, error) {
	window := logWindow{enabled: since != "" || until != ""}
	var err error
	if since != "" {
		window.since, err = time.Parse(time.RFC3339, since)
		if err != nil {
			return logWindow{}, fmt.Errorf("since must be an RFC 3339 timestamp")
		}
	}
	if until != "" {
		window.until, err = time.Parse(time.RFC3339, until)
		if err != nil {
			return logWindow{}, fmt.Errorf("until must be an RFC 3339 timestamp")
		}
	}
	if since != "" && until != "" && window.since.After(window.until) {
		return logWindow{}, fmt.Errorf("since must be earlier than or equal to until")
	}
	return window, nil
}

func addScanNote(payload map[string]any, stats scanStats) {
	var notes []string
	if stats.unknownTime > 0 {
		notes = append(notes, fmt.Sprintf("Skipped %d matching line(s) without a usable timestamp for the requested time window.", stats.unknownTime))
	}
	if stats.unavailable > 0 {
		notes = append(notes, fmt.Sprintf("Skipped %d file(s) that rotated or were pruned before they could be read.", stats.unavailable))
	}
	if stats.oversized > 0 {
		// No coverage field reports skipped line content, so the note does
		// (gormlin_bugs:412).
		notes = append(notes, fmt.Sprintf("Skipped %d line(s) of more than %d bytes: too long to read, so they were not searched.", stats.oversized, maxLogLineBytes))
	}
	if len(notes) > 0 {
		payload["note"] = strings.Join(notes, " ")
	}
}

// renderLogWhere answers "where are the logs": directory, current file,
// retention and a segment COUNT. Per-segment rows (newest first) are listed
// only when segmentLimit > 0, i.e. the caller passed an explicit limit.
func renderLogWhere(ctx context.Context, info diag.RetentionInfo, files []logFile, segmentLimit int) (map[string]any, int, error) {
	activeBytes, activeExists := int64(0), false
	if size, ok, err := regularFileSize(info.ActivePath); err != nil {
		return nil, 0, err
	} else if ok {
		activeBytes, activeExists = size, true
	}
	segments := make([]any, 0, min(segmentLimit, len(files)-1))
	missingSegments, segmentCount := 0, 0
	for _, file := range files[1:] {
		if err := ctx.Err(); err != nil {
			return nil, 0, err
		}
		if _, ok, err := regularFileSize(file.path); err != nil {
			return nil, 0, err
		} else if !ok {
			missingSegments++
			continue
		}
		segmentCount++
		if len(segments) >= segmentLimit {
			continue
		}
		entry := map[string]any{"path": file.path, "compressed": file.compressed, "bytes": file.bytes}
		rangeSource := "file_modified"
		if file.compressed {
			rangeSource = "segment_filename"
		} else {
			start, end, ok, err := legacyTimeRange(ctx, file)
			if err != nil {
				return nil, 0, err
			}
			if ok {
				file.start, file.end = start.UnixNano(), end.UnixNano()
				rangeSource = "log_records"
			}
		}
		entry["time_range_source"] = rangeSource
		if file.start != 0 {
			entry["start"] = time.Unix(0, file.start).UTC().Format(time.RFC3339Nano)
		}
		if file.end != 0 {
			entry["end"] = time.Unix(0, file.end).UTC().Format(time.RFC3339Nano)
		}
		segments = append(segments, entry)
	}
	keepingDays := info.Keeping.Hours() / 24
	maxAgeDays := info.MaxAge.Hours() / 24
	summary := fmt.Sprintf("Keeping %.1f days, %s of %s", keepingDays, formatLogBytes(info.CompressedBytes), formatLogBytes(info.BudgetBytes))
	if info.Keeping <= 0 {
		summary = fmt.Sprintf("Keeping up to %.0f days, %s of %s", maxAgeDays, formatLogBytes(info.CompressedBytes), formatLogBytes(info.BudgetBytes))
	}
	retention := map[string]any{"summary": summary, "keeping_days": keepingDays, "max_age_days": maxAgeDays, "compressed_bytes": info.CompressedBytes, "budget_bytes": info.BudgetBytes, "oldest": nil}
	if !info.Oldest.IsZero() {
		retention["oldest"] = info.Oldest.UTC().Format(time.RFC3339Nano)
	}
	current := map[string]any{"path": info.ActivePath, "exists": activeExists, "bytes": activeBytes}
	payload := map[string]any{"mode": "where", "directory": info.Directory, "current_file": current, "segment_count": segmentCount, "retention": retention, "truncated": false}
	if segmentLimit > 0 {
		payload["segments"] = segments
		payload["segments_returned"] = len(segments)
		if segmentCount > len(segments) {
			appendNote(payload, fmt.Sprintf("Listed the newest %d of %d segments; raise limit up to %d to list more.", len(segments), segmentCount, maxLogLimit))
		}
	} else if segmentCount > 0 {
		payload["note"] = fmt.Sprintf("%d retained segment(s) not listed; pass limit=N to list the newest N.", segmentCount)
	}
	if missingSegments > 0 {
		appendNote(payload, fmt.Sprintf("%d segment(s) rotated or were pruned while location was being read.", missingSegments))
	}
	return payload, segmentCount, nil
}

func formatLogBytes(value int64) string {
	if value >= 1<<30 {
		return fmt.Sprintf("%.1f GiB", float64(value)/(1<<30))
	}
	return fmt.Sprintf("%.0f MB", float64(value)/1_000_000)
}

func appendNote(payload map[string]any, addition string) {
	if current, ok := payload["note"].(string); ok && current != "" {
		payload["note"] = current + " " + addition
		return
	}
	payload["note"] = addition
}
