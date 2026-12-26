package palacecontext

import (
	"bytes"

	"encoding/json"

	"strings"
	"testing"

	"github.com/jeffpierce/gormlin/internal/seam"
)

func logRecords(t *testing.T, logs *bytes.Buffer) []map[string]any {
	t.Helper()
	var lines []map[string]any
	for _, line := range strings.Split(strings.TrimSpace(logs.String()), "\n") {
		var entry map[string]any
		if json.Unmarshal([]byte(line), &entry) == nil {
			lines = append(lines, entry)
		}
	}
	logs.Reset()
	return lines
}

var restartTurn = seam.PalacePreviousTurn{Source: seam.PalacePreviousSourceTurn,
	User:      "the transient embed failure keeps showing up as a WARN, is that right?",
	Assistant: "No: a failure that clears itself on retry is not a WARN. Options: A) demote it B) count a streak. Want me to fix it?"}
