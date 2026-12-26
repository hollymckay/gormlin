package message

import (
	"bufio"
	"bytes"

	"encoding/json"

	"testing"
)

// callEvents decodes every tool.call unit event in a JSON log.
func callEvents(t *testing.T, output *bytes.Buffer) []map[string]any {
	t.Helper()
	var events []map[string]any
	scanner := bufio.NewScanner(bytes.NewReader(output.Bytes()))
	scanner.Buffer(make([]byte, 1<<20), 1<<20)
	for scanner.Scan() {
		var line map[string]any
		if err := json.Unmarshal(scanner.Bytes(), &line); err != nil {
			t.Fatalf("log line is not JSON: %s (%v)", scanner.Bytes(), err)
		}
		if line["msg"] == "unit.end" && line["unit_kind"] == UnitKindToolCall {
			events = append(events, line)
		}
	}
	return events
}
