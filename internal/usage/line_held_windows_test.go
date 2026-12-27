//go:build windows

package usage

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jeffpierce/gormlin/internal/diag"
	"github.com/jeffpierce/gormlin/internal/homes"
	"github.com/jeffpierce/gormlin/internal/seam"
	"github.com/jeffpierce/gormlin/internal/usagelog"
	"golang.org/x/sys/windows"
)

func recordsFor(t *testing.T, logged string, msg string) []map[string]any {
	t.Helper()
	var found []map[string]any
	for _, raw := range strings.Split(strings.TrimSpace(logged), "\n") {
		var record map[string]any
		if err := json.Unmarshal([]byte(raw), &record); err != nil {
			t.Fatalf("log line %q: %v", raw, err)
		}
		if record["msg"] == msg {
			found = append(found, record)
		}
	}
	return found
}

func usageLines(t *testing.T, path string) []string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return strings.Split(strings.TrimSuffix(string(data), "\n"), "\n")
}

// A staged line never fails a turn and drains before the next write (gormlin_bugs:434).
func TestRefusedUsageLineKeepsTheTurnAndIsWrittenBeforeTheNext(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	var logged bytes.Buffer
	log := slog.New(slog.NewJSONHandler(&logged, nil))
	h, err := homes.Open(root, log)
	if err != nil {
		t.Fatal(err)
	}
	s := NewStore(h, log)
	rel := usagelog.Path(time.Now())
	finish := func(id seam.OpaqueID) {
		t.Helper()
		if err := s.FinishAttempt(ctx, id, seam.UsageAttemptResult{Outcome: "completed"}); err != nil {
			t.Fatalf("finish %s: %v", id, err)
		}
	}
	first := beginAttempt(t, s, "att-before-lock")
	finish(first)
	monthPath, err := h.Files.Path(rel)
	if err != nil {
		t.Fatal(err)
	}
	handle := holdUsageFileWithoutWriteShare(t, monthPath)
	second := beginAttempt(t, s, "att-while-held")
	// The turn completes: the refusal is bookkeeping, not the answer.
	finish(second)
	if lines := usageLines(t, monthPath); len(lines) != 1 {
		t.Fatalf("a held line was written anyway: %d lines", len(lines))
	}
	lost := recordsFor(t, logged.String(), "usage: append failed")
	if len(lost) != 1 || lost[0]["attempt_id"] != string(second) || lost[0]["path"] != rel || lost[0]["decision"] != "not_written" {
		t.Fatalf("staging was not recorded against the attempt and the file: %v", lost)
	}
	var settled map[string]any
	for _, record := range recordsFor(t, logged.String(), diag.UnitEventMessage) {
		fields, _ := record["fields"].(map[string]any)
		if record[seam.KeyUnitKind] == unitKindSettle && fields["attempt_id"] == string(second) {
			settled = record
		}
	}
	fields, _ := settled["fields"].(map[string]any)
	if settled == nil || fields["line_written"] != false || settled[seam.KeyOutcome] != "completed" ||
		settled[seam.KeyEffectState] != string(seam.EffectUnknown) {
		t.Fatalf("settled event = %v, want completed, line_written=false, effect_state=unknown", settled)
	}
	if err := windows.CloseHandle(handle); err != nil {
		t.Fatal(err)
	}
	third := beginAttempt(t, s, "att-after-release")
	finish(third)
	lines := usageLines(t, monthPath)
	if len(lines) != 3 {
		t.Fatalf("want the held line written before the next one, got %d lines: %q", len(lines), lines)
	}
	for i, attempt := range []seam.OpaqueID{first, second, third} {
		if !strings.Contains(lines[i], `"attempt":"`+string(attempt)+`"`) {
			t.Fatalf("line %d = %q, want attempt %s", i, lines[i], attempt)
		}
	}
	if written := recordsFor(t, logged.String(), "usage: held line appended"); len(written) != 1 || written[0]["attempt_id"] != string(second) {
		t.Fatalf("held-line receipt = %v", written)
	}
}

func holdUsageFileWithoutWriteShare(t *testing.T, path string) windows.Handle {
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
