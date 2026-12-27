package billing

import (
	"log/slog"
	"os"
	"testing"
	"time"

	"github.com/jeffpierce/gormlin/internal/filestore"
	"github.com/jeffpierce/gormlin/internal/usagelog"
)

func TestReplayGuardBookLoadsUsageLogOnFirstUseNotAtConstruction(t *testing.T) {
	files, err := filestore.New(t.TempDir(), nil)
	if err != nil {
		t.Fatal(err)
	}
	log := usagelog.New(files, nil)
	writer := newBook(log, slog.Default())
	if err := seedReportReadRows(writer); err != nil {
		t.Fatal(err)
	}

	reloaded := newBook(log, slog.Default())
	if reloaded.loaded || len(reloaded.byID) != 0 {
		t.Fatalf("construction replayed the usage log: loaded=%v reports=%d", reloaded.loaded, len(reloaded.byID))
	}
	if _, ok := reloaded.report("report-1"); !ok || !reloaded.loaded {
		t.Fatalf("first use did not load the report written by an earlier book: loaded=%v", reloaded.loaded)
	}
	if len(reloaded.byID) != 1 || len(reloaded.order) != 1 {
		t.Fatalf("loaded %d reports (order %d), want exactly one", len(reloaded.byID), len(reloaded.order))
	}
	// A held report must not suppress the identical refresh that drains it.
	r, _ := reloaded.report("report-1")
	r.ID, r.SourceDigest = "report-2", "digest-2"
	r.ObservedAt = r.ObservedAt.AddDate(0, 1, 0)
	month, err := files.Path(usagelog.Path(r.ObservedAt))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(month, 0700); err != nil {
		t.Fatal(err)
	}
	snapshot := func(b *book) sourceSnapshot {
		t.Helper()
		s, err := b.snapshot(r.Source.ID, r.SourceDigest, formatTime(r.WindowStart), formatTime(r.WindowEnd))
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	if err := reloaded.save(r); err != nil {
		t.Fatal(err)
	}
	if s := snapshot(reloaded); s.Report != nil || s.LastState != "held" || s.LastReason != "saved for retry; not yet in the usage log" {
		t.Errorf("held report cached=%v state=%q", s.Report != nil, s.LastState)
	}
	if err := os.Remove(month); err != nil {
		t.Fatal(err)
	}
	r.ID, r.ObservedAt = "report-3", r.ObservedAt.Add(time.Second)
	if err := reloaded.save(r); err != nil {
		t.Fatal(err)
	}
	if s := snapshot(reloaded); s.Report == nil || s.Report.ID != r.ID || s.LastState != "success" {
		t.Error("identical refresh did not become latest")
	}
	restarted := newBook(usagelog.New(files, nil), slog.Default())
	if s := snapshot(restarted); s.Report == nil || s.Report.ID != r.ID {
		t.Error("refresh missing on restart")
	}
	if _, ok := restarted.report("report-2"); !ok {
		t.Error("staged report not drained")
	}
}
