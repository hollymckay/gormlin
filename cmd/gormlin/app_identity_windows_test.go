//go:build windows

package main

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"strings"
	"testing"

	"github.com/jeffpierce/gormlin/internal/appidentity"
)

func appIdentityRecords(t *testing.T, s appIdentityState) []map[string]any {
	t.Helper()
	var buf bytes.Buffer
	logAppIdentity(slog.New(slog.NewJSONHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug})), s)
	var out []map[string]any
	for _, line := range strings.Split(strings.TrimSpace(buf.String()), "\n") {
		var rec map[string]any
		if err := json.Unmarshal([]byte(line), &rec); err != nil {
			t.Fatalf("log line %q: %v", line, err)
		}
		out = append(out, rec)
	}
	return out
}

// The bad launch of bug 569: Start-Process from the Store PowerShell. Boot
// must say so at ERROR with the package, what it breaks and the fix.
func TestAppIdentityForeignPackageIsError(t *testing.T) {
	recs := appIdentityRecords(t, appIdentityState{
		pkg:     appidentity.Package{FullName: "Microsoft.PowerShell_7.7.0.0_x64__8wekyb3d8bbwe", AUMID: "Microsoft.PowerShell_8wekyb3d8bbwe!App"},
		applied: appidentity.ID,
	})
	if len(recs) != 2 {
		t.Fatalf("records = %d, want identity ERROR and apply receipt: %v", len(recs), recs)
	}
	e := recs[0]
	if e["level"] != "ERROR" || e["package_full_name"] != "Microsoft.PowerShell_7.7.0.0_x64__8wekyb3d8bbwe" ||
		e["package_aumid"] != "Microsoft.PowerShell_8wekyb3d8bbwe!App" || e["receipt"] != true {
		t.Fatalf("identity record = %v", e)
	}
	if fix, _ := e["fix"].(string); !strings.Contains(fix, "Win32_Process Create") || !strings.Contains(fix, "Start menu") {
		t.Fatalf("fix = %q", fix)
	}
	if r := recs[1]; r["level"] != "INFO" || r["aumid"] != "Gormlin" || r["result"] != "applied" ||
		r["route"] != "SetCurrentProcessExplicitAppUserModelID" {
		t.Fatalf("apply receipt = %v", r)
	}
}
