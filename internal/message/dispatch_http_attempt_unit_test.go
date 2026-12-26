package message

import (
	"bytes"

	"encoding/json"

	"strings"
	"testing"

	"github.com/jeffpierce/gormlin/internal/diag"
)

// unitRecords decodes every unit.end record the logger wrote.
func unitRecords(t *testing.T, logs *bytes.Buffer) []map[string]any {
	t.Helper()
	var out []map[string]any
	for _, line := range strings.Split(strings.TrimSpace(logs.String()), "\n") {
		var decoded map[string]any
		if json.Unmarshal([]byte(line), &decoded) == nil && decoded["msg"] == diag.UnitEventMessage {
			out = append(out, decoded)
		}
	}
	return out
}
