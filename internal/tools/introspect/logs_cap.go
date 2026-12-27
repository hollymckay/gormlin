package introspect

import (
	"encoding/json"
	"fmt"
	"time"
	"unicode/utf8"
)

func marshalCapped(payload map[string]any, arrayFields ...string) ([]byte, bool, error) {
	reportLogOmissions(payload)
	body, err := json.Marshal(payload)
	if err != nil || utf8.RuneCount(body) <= maxLogRunes {
		return body, false, err
	}
	payload["truncated"] = true
	appendNote(payload, "Output reached the 20000 rune cap; older lines or segments were omitted.")
	for _, field := range arrayFields {
		values, ok := payload[field].([]any)
		if !ok {
			continue
		}
		for len(values) > 0 {
			if field == "lines" && len(values) == 1 {
				fitted, err := cutOnlyLine(payload, values)
				if err != nil {
					return nil, false, err
				}
				if fitted {
					body, err = json.Marshal(payload)
					return body, true, err
				}
			}
			if field == "lines" && payload["mode"] == "tail" {
				values = values[1:]
			} else {
				values = values[:len(values)-1]
			}
			payload[field] = values
			reportLogOmissions(payload)
			body, err = json.Marshal(payload)
			if err != nil {
				return nil, false, err
			}
			if utf8.RuneCount(body) <= maxLogRunes {
				return body, true, nil
			}
		}
	}
	body, err = json.Marshal(payload)
	if err != nil {
		return nil, false, err
	}
	if utf8.RuneCount(body) > maxLogRunes {
		return nil, false, fmt.Errorf("log response metadata exceeds the output limit")
	}
	return body, true, nil
}

// cutOnlyLine keeps the beginning of the one remaining line, cut to what fits and marked as cut.
// The line was masked before it got here, so the cut text is masked too.
func cutOnlyLine(payload map[string]any, values []any) (bool, error) {
	line, ok := values[0].(string)
	if !ok {
		return false, nil
	}
	const mark = " [line cut to fit the output limit]"
	runes := []rune(line)
	fits := func(n int) (bool, error) {
		payload["lines"] = []any{string(runes[:n]) + mark}
		reportLogOmissions(payload)
		body, err := json.Marshal(payload)
		return err == nil && utf8.RuneCount(body) <= maxLogRunes, err
	}
	lo, hi := 0, len(runes)
	for lo < hi {
		mid := (lo + hi + 1) / 2
		ok, err := fits(mid)
		if err != nil {
			return false, err
		}
		if ok {
			lo = mid
		} else {
			hi = mid - 1
		}
	}
	if ok, err := fits(lo); err != nil || !ok {
		payload["lines"] = values
		return false, err
	}
	return true, nil
}

// The array order differs by mode, but both modes keep the newest records.
func reportLogOmissions(payload map[string]any) {
	lines, ok := payload["lines"].([]any)
	if !ok {
		return
	}
	total, _ := payload["matches"].(int)
	if payload["mode"] == "tail" {
		total, _ = payload["total_lines"].(int)
	}
	payload["returned_lines"] = len(lines)
	if total > len(lines) {
		payload["omitted_older_lines"] = total - len(lines)
	}
}

func optionalTime(value time.Time, raw string) any {
	if raw == "" || value.IsZero() {
		return nil
	}
	return value.Format(time.RFC3339Nano)
}

func stringsToAny(values []string) []any {
	out := make([]any, len(values))
	for i := range values {
		out[i] = values[i]
	}
	return out
}
