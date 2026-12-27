package billing

import (
	"errors"
	"log/slog"
	"sync"
	"time"

	"github.com/jeffpierce/gormlin/internal/seam"
	"github.com/jeffpierce/gormlin/internal/usagelog"
)

// maxRetainedReports bounds the reports held in memory; the usage log keeps
// every report on disk, and reaching the bound is logged, not silent.
const maxRetainedReports = 256

type sourceSnapshot struct {
	Report      *seam.BillingReport
	LastAttempt *time.Time
	LastState   string
	LastReason  string
}

type attemptNote struct {
	at            time.Time
	state, reason string
}

// book is the in-memory view of billing reports (lines of the usage log) and
// of the last refresh attempt per source window (which ends with the process).
type book struct {
	log          *usagelog.Log
	slog         *slog.Logger
	mu           sync.Mutex
	byID         map[seam.OpaqueID]seam.BillingReport
	order        []seam.OpaqueID
	latest       map[string]seam.OpaqueID
	attempts     map[string]attemptNote
	attemptOrder []string
	loaded       bool // the usage log has been folded into byID (loadLocked)
	lookup       func(func(seam.BillingReport) bool) (seam.BillingReport, bool, error)
}

func newBook(log *usagelog.Log, logger *slog.Logger) *book {
	b := &book{log: log, slog: logger, byID: map[seam.OpaqueID]seam.BillingReport{},
		latest: map[string]seam.OpaqueID{}, attempts: map[string]attemptNote{}}
	b.lookup = log.FindBilling
	return b
}

func windowKey(sourceID, digest, start, end string) string {
	return sourceID + "\x00" + digest + "\x00" + start + "\x00" + end
}

func reportKey(r seam.BillingReport) string {
	return windowKey(r.Source.ID, r.SourceDigest, formatTime(r.WindowStart), formatTime(r.WindowEnd))
}

func (b *book) snapshot(sourceID, digest, start, end string) (sourceSnapshot, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.loadLocked()
	var out sourceSnapshot
	key := windowKey(sourceID, digest, start, end)
	report, ok, err := b.latestReport(key)
	if err != nil {
		return out, err
	}
	if ok {
		report.Rows, report.RowsOmitted = []seam.BillingRow{}, true
		if report.Totals == nil || report.PageSHA256 == nil {
			return out, errors.New("retained billing report has missing arrays")
		}
		out.Report = &report
	}
	if note, ok := b.attempts[key]; ok {
		at := note.at
		out.LastAttempt, out.LastState, out.LastReason = &at, note.state, note.reason
	}
	return out, nil
}

// save appends the report to the usage log, then makes it the newest in
// memory. A fetch that returns the same provider pages and totals as the
// newest report is not written again; the attempt is still noted.
func (b *book) save(report seam.BillingReport) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.loadLocked()
	key := reportKey(report)
	prior, ok, err := b.latestReport(key)
	if err != nil {
		return err
	}
	if ok {
		if prior.ObservedOrganizationID == "" || report.ObservedOrganizationID == "" ||
			prior.ObservedOrganizationID == report.ObservedOrganizationID {
			report.PreviousReportID = prior.ID
			if sameContent(prior, report) {
				b.note(key, attemptNote{at: report.ObservedAt, state: "success"})
				b.slog.Info("billing: report unchanged", "module", "billing", "source_id", report.Source.ID,
					"report_id", prior.ID, "decision", "not_written")
				return nil
			}
		}
	}
	written, err := b.log.Append(usagelog.Line{Kind: usagelog.KindBilling, At: report.ObservedAt, Billing: &report})
	if err != nil {
		return err
	}
	if !written {
		const reason = "saved for retry; not yet in the usage log"
		b.note(key, attemptNote{at: report.ObservedAt, state: "held", reason: reason})
		b.slog.Info("billing: report staged", "module", "billing", "report_id", report.ID, "decision", "held_for_retry", "reason", reason)
		return nil
	}
	b.retain(report)
	b.note(key, attemptNote{at: report.ObservedAt, state: "success"})
	b.slog.Info("billing: report written", "module", "billing", "source_id", report.Source.ID, "report_id", report.ID,
		"path", usagelog.Path(report.ObservedAt), "decision", "written")
	return nil
}

func sameContent(a, b seam.BillingReport) bool {
	if len(a.PageSHA256) != len(b.PageSHA256) {
		return false
	}
	for i := range a.PageSHA256 {
		if a.PageSHA256[i] != b.PageSHA256[i] {
			return false
		}
	}
	return a.RowCount == b.RowCount
}

func (b *book) fail(sourceID, digest, start, end, reason string, at time.Time) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.note(windowKey(sourceID, digest, start, end), attemptNote{at: at, state: "failure", reason: reason})
}

func (b *book) report(id seam.OpaqueID) (seam.BillingReport, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.loadLocked()
	report, ok := b.byID[id]
	if ok {
		return report, true
	}
	report, ok, err := b.find(func(r seam.BillingReport) bool { return r.ID == id })
	return report, ok && err == nil
}

func formatTime(value time.Time) string { return value.UTC().Format(time.RFC3339Nano) }
