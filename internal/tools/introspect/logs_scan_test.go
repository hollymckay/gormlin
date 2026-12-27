package introspect

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// One log line over maxLogLineBytes must not fail the scan or hide the next
// line (gormlin_bugs:412).
func TestScanOneLogSkipsOverlongLine(t *testing.T) {
	path := filepath.Join(t.TempDir(), "gormlin.log")
	body := "before\n" + strings.Repeat("x", maxLogLineBytes+10) + "\nafter\n"
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	lines, _, err := scanOneLog(context.Background(), logFile{path: path}, 10, nil, logWindow{})
	if err != nil {
		t.Fatalf("scan failed on an over-long line: %v", err)
	}
	if len(lines) != 2 || lines[0] != "after" || lines[1] != "before" {
		t.Fatalf("lines = %q, want after and before", lines)
	}
}