package browser

import (
	"bytes"

	"encoding/json"
	"log/slog"
	"strings"
	"testing"
)

type nativeTimeout struct{}

func (nativeTimeout) Error() string         { return "timeout" }
func (nativeTimeout) ReadErrorCode() string { return "timeout" }

// captureLogs routes slog's default logger to a buffer at DEBUG for one test
// and returns a counter of records by level and message.
func captureLogs(t *testing.T) func(level, msg string) int {
	t.Helper()
	var buf bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug})))
	t.Cleanup(func() { slog.SetDefault(previous) })
	return func(level, msg string) int {
		n := 0
		for _, line := range strings.Split(buf.String(), "\n") {
			var record map[string]any
			if json.Unmarshal([]byte(line), &record) != nil {
				continue
			}
			if record["level"] == level && (msg == "" || record["msg"] == msg) {
				n++
			}
		}
		return n
	}
}
