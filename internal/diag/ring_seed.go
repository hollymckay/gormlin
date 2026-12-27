package diag

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"log/slog"
	"strconv"
	"time"
)

const PreviousLogReadLimit = 4 << 20

// SeedPrevious reads the newest bounded tail from retained segments followed
// by path, before the new file sink appends. It imports only the WARN/ERROR
// crash report records that carry a person_can sentence.
func (r *Ring) SeedPrevious(path string, maxBytes int64) error {
	return r.SeedPreviousFormatBefore(path, maxBytes, "json", time.Time{})
}

// SeedPreviousFormatBefore imports bounded WARN/ERROR records from the active
// and retained segments. A nonzero cutoff excludes records emitted during the
// current process, which lets boot reseed after loading persisted sink intent.
func (r *Ring) SeedPreviousFormatBefore(path string, maxBytes int64, format string, cutoff time.Time) error {
	if format != "json" && format != "text" {
		return errors.New("diag: previous log format must be text or json")
	}
	data, err := ReadPreviousTail(path, maxBytes)
	if err != nil {
		return err
	}
	return r.seedPreviousBytes(data, format, cutoff)
}

func (r *Ring) seedPreviousBytes(data []byte, format string, cutoff time.Time) error {
	if format != "json" && format != "text" {
		return errors.New("diag: previous log format must be text or json")
	}
	rows := parsePreviousFormat(data, format)
	if !cutoff.IsZero() {
		kept := rows[:0]
		for _, row := range rows {
			if !row.Time.IsZero() && row.Time.Before(cutoff) {
				kept = append(kept, row)
			}
		}
		rows = kept
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.previousLost = 0
	if len(rows) > PreviousRingCapacity {
		r.previousLost = uint64(len(rows) - PreviousRingCapacity)
		rows = rows[len(rows)-PreviousRingCapacity:]
	}
	for i := range rows {
		rows[i].Seq = 0
		rows[i].PreviousSession = true
	}
	r.previous = rows
	return nil
}

func parsePreviousFormat(data []byte, _ string) []Entry {
	// A live format switch may leave both encodings in one rotated file.
	// Preserve their original order rather than dropping the earlier format.
	var rows []Entry
	scanner := bufio.NewScanner(bytes.NewReader(data))
	scanner.Buffer(make([]byte, 64<<10), PreviousLogReadLimit)
	for scanner.Scan() {
		line := scanner.Bytes()
		if bytes.HasPrefix(bytes.TrimSpace(line), []byte("{")) {
			rows = append(rows, parsePrevious(line)...)
		} else {
			rows = append(rows, parsePreviousText(line)...)
		}
	}
	return rows
}

func parsePreviousText(data []byte) []Entry {
	rows := make([]Entry, 0, PreviousRingCapacity)
	scanner := bufio.NewScanner(bytes.NewReader(data))
	scanner.Buffer(make([]byte, 64<<10), PreviousLogReadLimit)
	for scanner.Scan() {
		fields, ok := parseTextFields(scanner.Text())
		if !ok || (fields["level"] != "WARN" && fields["level"] != "ERROR") {
			continue
		}
		when, err := time.Parse(time.RFC3339Nano, fields["time"])
		if err != nil {
			continue
		}
		attrs := make(map[string]string)
		for key, value := range fields {
			if !importedKey(key) {
				continue
			}
			if len(attrs) < MaxDiagnosticAttrs || priorityAttr(key) {
				attrs[key] = importedValue(key, value)
			}
		}
		if len(attrs) > MaxDiagnosticAttrs {
			for key := range attrs {
				if !priorityAttr(key) {
					delete(attrs, key)
					if len(attrs) <= MaxDiagnosticAttrs {
						break
					}
				}
			}
		}
		row, keep := previousEntry(when, fields["level"], fields["msg"], attrs)
		if keep {
			rows = append(rows, row)
		}
	}
	return rows
}

func parseTextFields(line string) (map[string]string, bool) {
	fields := make(map[string]string)
	for pos := 0; pos < len(line); {
		for pos < len(line) && line[pos] == ' ' {
			pos++
		}
		if pos == len(line) {
			break
		}
		start := pos
		for pos < len(line) && line[pos] != '=' && line[pos] != ' ' {
			pos++
		}
		if pos == start || pos >= len(line) || line[pos] != '=' {
			return nil, false
		}
		key := line[start:pos]
		pos++
		if pos < len(line) && line[pos] == '"' {
			valueStart := pos
			pos++
			escaped := false
			for pos < len(line) {
				if escaped {
					escaped = false
					pos++
					continue
				}
				if line[pos] == '\\' {
					escaped = true
					pos++
					continue
				}
				if line[pos] == '"' {
					pos++
					break
				}
				pos++
			}
			if pos > len(line) || line[pos-1] != '"' {
				return nil, false
			}
			value, err := strconv.Unquote(line[valueStart:pos])
			if err != nil {
				return nil, false
			}
			fields[key] = value
		} else {
			valueStart := pos
			for pos < len(line) && line[pos] != ' ' {
				pos++
			}
			fields[key] = line[valueStart:pos]
		}
	}
	return fields, true
}

func previousEntry(when time.Time, level, message string, attrs map[string]string) (Entry, bool) {
	// After a restart only a crash report still means something: every other
	// problem is found again by the new session if it is still there.
	personCan := attrs[PersonCan]
	if personCan == "" || !crashEffect(attrs["effect"]) {
		return Entry{}, false
	}
	delete(attrs, PersonCan)
	entry := Entry{Time: when, Level: level, Message: bound(message, MaxDiagnosticValue), Attrs: attrs,
		PersonCan: bound(personCan, MaxDiagnosticValue), PreviousSession: true}
	entry.Module = attrs["module"]
	entry.OperationID = firstAttr(attrs, "operation_id", "op_id", "command_id")
	entry.TraceID = attrs["trace_id"]
	entry.ErrorType = firstAttr(attrs, "error_type", "cause_type")
	entry.Cause = firstAttr(attrs, "cause", "error", "reason")
	return entry, true
}

func parsePrevious(data []byte) []Entry {
	rows := make([]Entry, 0, PreviousRingCapacity)
	scanner := bufio.NewScanner(bytes.NewReader(data))
	scanner.Buffer(make([]byte, 64<<10), PreviousLogReadLimit)
	for scanner.Scan() {
		var raw map[string]json.RawMessage
		if json.Unmarshal(scanner.Bytes(), &raw) != nil {
			continue
		}
		var level, message string
		_ = json.Unmarshal(raw["level"], &level)
		_ = json.Unmarshal(raw["msg"], &message)
		if level != "WARN" && level != "ERROR" {
			continue
		}
		var when time.Time
		_ = json.Unmarshal(raw["time"], &when)
		attrs := make(map[string]string)
		for key, value := range raw {
			if !importedKey(key) {
				continue
			}
			var text string
			if json.Unmarshal(value, &text) != nil {
				if key == "cause" {
					nestedCauseAttrs(attrs, value)
				}
				continue
			}
			if len(attrs) < MaxDiagnosticAttrs || priorityAttr(key) {
				attrs[key] = importedValue(key, text)
			}
		}
		if len(attrs) > MaxDiagnosticAttrs {
			for key := range attrs {
				if !priorityAttr(key) {
					delete(attrs, key)
					if len(attrs) <= MaxDiagnosticAttrs {
						break
					}
				}
			}
		}
		row, keep := previousEntry(when, level, message, attrs)
		if keep {
			rows = append(rows, row)
		}
	}
	_ = scanner.Err()
	return rows
}

var _ slog.Handler = (*ringHandler)(nil)
