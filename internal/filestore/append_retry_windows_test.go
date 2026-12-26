//go:build windows

package filestore

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"os"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/windows"
)

// holdWithoutWriteShare opens path the way another program's reader does: it
// asks for read access and shares only reads, so any open for write is refused
// with a sharing violation.
func holdWithoutWriteShare(t *testing.T, path string) windows.Handle {
	t.Helper()
	name, err := windows.UTF16PtrFromString(path)
	if err != nil {
		t.Fatal(err)
	}
	handle, err := windows.CreateFile(name, windows.GENERIC_READ,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_DELETE, nil, windows.OPEN_EXISTING, windows.FILE_ATTRIBUTE_NORMAL, 0)
	if err != nil {
		t.Fatalf("hold %s without write sharing: %v", path, err)
	}
	return handle
}

func appendFileLines(t *testing.T, path string) []string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return strings.Split(strings.TrimSuffix(string(data), "\n"), "\n")
}

// recordFor returns the first logged record whose message is msg.
func recordFor(t *testing.T, logged string, msg string) map[string]any {
	t.Helper()
	for _, raw := range strings.Split(strings.TrimSpace(logged), "\n") {
		var record map[string]any
		if err := json.Unmarshal([]byte(raw), &record); err != nil {
			t.Fatalf("log line %q: %v", raw, err)
		}
		if record["msg"] == msg {
			return record
		}
	}
	t.Fatalf("no %q record in:\n%s", msg, logged)
	return nil
}

// gormlin_bugs:434: five finished turns lost their usage lines because the
// append did not retry a Windows sharing violation. A handle that closes inside
// the budget now costs a wait, not the line: exactly one line, one receipt with
// the attempt count.
func TestAppendWaitsOutASharingViolationAndWritesOneLine(t *testing.T) {
	var logged bytes.Buffer
	s, err := New(t.TempDir(), slog.New(slog.NewJSONHandler(&logged, nil)))
	if err != nil {
		t.Fatal(err)
	}
	rel := "usage/2026-11.jsonl"
	if err := s.AppendJSONL(rel, map[string]string{"attempt": "first"}); err != nil {
		t.Fatal(err)
	}
	path, err := s.Path(rel)
	if err != nil {
		t.Fatal(err)
	}
	handle := holdWithoutWriteShare(t, path)
	// The refusal the fix retries: the same open the append makes, without the
	// retry, is refused outright. This is the pre-fix append path.
	if _, rawErr := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600); rawErr == nil || !strings.Contains(rawErr.Error(), "being used by another process") {
		t.Fatalf("held handle did not refuse a plain open for write: %v", rawErr)
	}
	released := make(chan struct{})
	go func() {
		defer close(released)
		time.Sleep(25 * time.Millisecond)
		_ = windows.CloseHandle(handle)
	}()
	appendErr := s.AppendJSONL(rel, map[string]string{"attempt": "second"})
	<-released
	if appendErr != nil {
		t.Fatalf("append while a handle closed inside the budget: %v", appendErr)
	}
	lines := appendFileLines(t, path)
	if len(lines) != 2 || !strings.Contains(lines[1], `"attempt":"second"`) {
		t.Fatalf("want the first line and exactly one new one, got %d lines: %q", len(lines), lines)
	}
	record := recordFor(t, logged.String(), "filestore append waited for another handle on the file")
	if attempts, _ := record["attempts"].(float64); attempts < 2 {
		t.Fatalf("retry receipt attempts = %v, want at least 2", record["attempts"])
	}
	if record["outcome"] != "opened" || record["path"] != rel {
		t.Fatalf("retry receipt = %v", record)
	}
}
