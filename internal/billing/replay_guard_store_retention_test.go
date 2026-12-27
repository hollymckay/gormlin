package billing

import (
	"log/slog"
	"os"
	"testing"

	"github.com/jeffpierce/gormlin/internal/filestore"
	"github.com/jeffpierce/gormlin/internal/usagelog"
)

func TestReplayGuardBillingWindowRecoversAfterIncompleteReplay(t *testing.T) {
	if os.Geteuid() == 0 || os.Geteuid() == -1 {
		t.Skip("chmod cannot deny reads")
	}
	files, err := filestore.New(t.TempDir(), nil)
	if err != nil {
		t.Fatal(err)
	}
	log := usagelog.New(files, nil)
	writer := newBook(log, slog.Default())
	if err := seedReportReadRows(writer); err != nil {
		t.Fatal(err)
	}
	r, ok := writer.report("report-1")
	if !ok {
		t.Fatal("missing initial report")
	}
	other := r
	other.ID, other.SourceDigest = "other", "other-window"
	if err := writer.save(other); err != nil {
		t.Fatal(err)
	}
	r.ID, r.ObservedAt, r.PageSHA256 = "second", r.ObservedAt.AddDate(0, 1, 0), []string{"second"}
	if err := writer.save(r); err != nil {
		t.Fatal(err)
	}
	path, err := files.Path(usagelog.Path(r.ObservedAt))
	if err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	mode := func(m os.FileMode) {
		t.Helper()
		if err := os.Chmod(path, m); err != nil {
			t.Fatal(err)
		}
	}
	b := newBook(log, slog.Default())
	snapshot := func() (sourceSnapshot, error) {
		return b.snapshot(r.Source.ID, r.SourceDigest, formatTime(r.WindowStart), formatTime(r.WindowEnd))
	}
	t.Cleanup(func() { mode(info.Mode()) })
	mode(0)
	if snap, err := snapshot(); err == nil || snap.Report != nil {
		t.Error("snapshot trusted incomplete replay")
	}
	mode(info.Mode())
	if snap, err := snapshot(); err != nil || snap.Report == nil || snap.Report.ID != r.ID {
		t.Error("snapshot missed the recovered report")
	}
	resident := func() (sourceSnapshot, error) {
		return b.snapshot(other.Source.ID, other.SourceDigest, formatTime(other.WindowStart), formatTime(other.WindowEnd))
	}
	if snap, err := resident(); err != nil || snap.Report == nil || snap.Report.ID != other.ID {
		t.Fatal("could not confirm the resident report")
	}
	r.ID, r.ObservedAt, r.PageSHA256 = "third", r.ObservedAt.AddDate(0, 1, 0), []string{"third"}
	mode(0)
	if snap, err := resident(); err != nil || snap.Report == nil || snap.Report.ID != other.ID {
		t.Error("snapshot lost the confirmed resident report")
	}
	if err := b.save(r); err != nil {
		t.Fatalf("save lost the confirmed predecessor: %v", err)
	}
	if saved, ok := b.report(r.ID); !ok || saved.PreviousReportID != "second" {
		t.Error("save did not link the recovered report")
	}
}
