package diag

import (
	"compress/gzip"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Jeff, 2026-11-29 ~12:27 PT: 'so we log so much so fast they roll before they can be used to troubleshoot which
// defeats the purpose of logging' (gormlin_bugs:411). At his INFO level the sink used to keep only a 6-hour,
// 256 MiB window whatever Admin said. Retention is now the configured age and budget at every level: a busy INFO log
// keeps every rolled segment that fits, and nothing is pruned for being 'verbose'.
func TestRollingAtInfoKeepsEverySegmentTheRetentionPolicyAllows(t *testing.T) {
	path := filepath.Join(t.TempDir(), "diag.jsonl")
	// History from earlier sessions, as a restart finds it: one segment that ended 7 hours ago (past the old 6-hour
	// verbose window, which pruned exactly these: live receipt 'diag.log.pruned' cause=verbose_window
	// cap_window=21600000000000 at 13:40:05 PT that day) and one that ended 2 days ago.
	now := time.Now()
	var history []string
	for _, age := range []time.Duration{7 * time.Hour, 48 * time.Hour} {
		end := now.Add(-age)
		segment := fmt.Sprintf("%s.segment-%d-%d.gz", path, end.Add(-5*time.Minute).UnixNano(), end.UnixNano())
		file, err := os.Create(segment)
		if err != nil {
			t.Fatal(err)
		}
		gz := gzip.NewWriter(file)
		_, _ = gz.Write([]byte(`{"time":"` + end.Format(time.RFC3339Nano) + `","level":"INFO","msg":"history"}` + "\n"))
		if err := gz.Close(); err != nil {
			t.Fatal(err)
		}
		if err := file.Close(); err != nil {
			t.Fatal(err)
		}
		history = append(history, segment)
	}
	sink, err := NewFileSink(path, 128, 2)
	if err != nil {
		t.Fatal(err)
	}
	h := New(sink)
	h.SetLevel(slog.LevelInfo)
	h.SetModules([]string{"palace"})
	if !h.Verbose() {
		t.Fatal("INFO with a debug module on is verbose")
	}
	logger := slog.New(h)
	for i := 0; i < 24; i++ {
		logger.Info("rotation", "index", i, "payload", strings.Repeat("x", 220))
	}
	if err := sink.Close(); err != nil {
		t.Fatal(err)
	}
	info, err := InspectRetention(path, DefaultLogRetentionBudgetBytes, DefaultLogRetentionAge)
	if err != nil {
		t.Fatal(err)
	}
	if len(info.Segments) < 20 {
		t.Fatalf("verbose logging kept %d rolled segments of ~25; retention must follow the configured policy, not a verbose cap", len(info.Segments))
	}
	for _, segment := range history {
		if _, err := os.Stat(segment); err != nil {
			t.Fatalf("history inside the 30-day policy was removed at INFO: %s: %v", filepath.Base(segment), err)
		}
	}
	active, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(active), "verbose_window") || strings.Contains(string(active), "verbose_bytes") {
		t.Fatal("a segment was pruned for being verbose")
	}
}
