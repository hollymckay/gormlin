package billing

import "github.com/jeffpierce/gormlin/internal/seam"

// All cache ownership is bounded globally, not once per source/window. Returned
// values may remain live in callers until their request finishes; eviction does
// not mutate those immutable reports. Durable history is the lookup authority.
func (b *book) retain(report seam.BillingReport) {
	if _, exists := b.byID[report.ID]; exists {
		return
	}
	b.byID[report.ID] = report
	b.order = append(b.order, report.ID)
	b.latest[reportKey(report)] = report.ID
	if len(b.order) <= maxRetainedReports {
		return
	}
	id := b.order[0]
	key := reportKey(b.byID[id])
	delete(b.byID, id)
	if b.latest[key] == id {
		delete(b.latest, key)
	}
	copy(b.order, b.order[1:])
	b.order[len(b.order)-1] = ""
	b.order = b.order[:len(b.order)-1]
	b.slog.Debug("billing: report evicted from memory", "module", "billing", "report_id", id,
		"bound", maxRetainedReports, "resident", len(b.byID), "decision", "reload_from_durable_history")
}

func (b *book) note(key string, note attemptNote) {
	if _, exists := b.attempts[key]; !exists {
		if len(b.attemptOrder) == maxRetainedReports {
			delete(b.attempts, b.attemptOrder[0])
			copy(b.attemptOrder, b.attemptOrder[1:])
			b.attemptOrder = b.attemptOrder[:len(b.attemptOrder)-1]
		}
		b.attemptOrder = append(b.attemptOrder, key)
	}
	b.attempts[key] = note
}

// Do not insert demand reads into latest: reading an old ID must not replace
// a window's newer report, and returning a body needs no extra cache ownership.
func (b *book) find(match func(seam.BillingReport) bool) (seam.BillingReport, bool, error) {
	if b.lookup == nil {
		return seam.BillingReport{}, false, nil
	}
	report, ok, err := b.lookup(match)
	if err != nil {
		b.slog.Error("billing: durable report lookup failed", "module", "billing", "cause", err.Error())
	}
	return report, ok, err
}

func (b *book) latestReport(key string) (seam.BillingReport, bool, error) {
	if id, ok := b.latest[key]; ok {
		return b.byID[id], true, nil
	}
	report, ok, err := b.find(func(r seam.BillingReport) bool { return reportKey(r) == key })
	if err != nil || !ok {
		return seam.BillingReport{}, false, err
	}
	b.retain(report)
	// An incomplete replay may have retained the body without its latest pointer.
	b.latest[key] = report.ID
	return report, true, nil
}
