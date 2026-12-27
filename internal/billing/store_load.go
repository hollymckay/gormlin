package billing

import (
	"time"

	"github.com/jeffpierce/gormlin/internal/usagelog"
)

// loadLocked folds the retained billing reports out of the usage log, once, on
// the first read or write of the book. It used to run when the book was made,
// which replayed the whole usage log (a second and third time, after the usage
// store's own replay) on the path to the first painted chat; nothing in the
// chat reads billing, so the cost now falls on the first billing query or
// refresh. The caller holds b.mu. Reports appended before the first load are
// not possible: save loads first, then appends.
func (b *book) loadLocked() {
	if b.loaded || b.log == nil {
		return
	}
	b.loaded = true
	started := time.Now()
	coverage := b.log.ReplayWithCoverage(func(line usagelog.Line) {
		if line.Kind == usagelog.KindBilling && line.Billing != nil {
			b.retain(*line.Billing)
		}
	})
	// Only a gap among the replayed months can hide a newer report for a retained window.
	if coverage.ListingFailed || coverage.UnreadableFiles != 0 || coverage.UnreadableLines != 0 {
		clear(b.latest)
		b.slog.Warn("billing: incomplete report replay", "module", "billing", "decision", "latest_from_durable_lookup",
			"listing_failed", coverage.ListingFailed, "unreadable_files", coverage.UnreadableFiles, "unreadable_lines", coverage.UnreadableLines)
	}
	b.slog.Info("billing: reports loaded", "module", "billing", "reports", len(b.byID),
		"elapsed_ms", time.Since(started).Milliseconds(), "trigger", "first_use")
}
