package goals

import "github.com/jeffpierce/gormlin/internal/seam"

const accountingList = "accounting"

// dropReplacedRequests leaves the request list and breakdowns out of every usage record that has a newer one of the same
// completion, and returns how many it changed. Such a list is as long as the goal's requests (22 MB for 9,499 of them)
// and nothing in the program reads it. The record keeps its place, totals, state, time and identity, and the sidecar
// keeps all of it. The record list is copied first: readers may hold the old one.
func (h *goalHistory) dropReplacedRequests() int {
	changed, newer := 0, map[seam.OpaqueID]bool{}
	for i := len(h.Accounting) - 1; i >= 0; i-- {
		id, a := h.Accounting[i].CompletionReceiptID, h.Accounting[i].Accounting
		if newer[id] && (a.Attempts != nil || a.Breakdowns != nil) {
			if changed == 0 {
				h.Accounting = append([]seam.GoalAccountingSnapshot(nil), h.Accounting...)
			}
			h.Accounting[i].Accounting.Attempts, h.Accounting[i].Accounting.Breakdowns = nil, nil
			changed++
		}
		newer[id] = true
	}
	return changed
}

// accountingPayload is a usage record as a history page shows it. One kept without its requests says so, so that it
// does not read as a completion that had none.
func accountingPayload(a seam.GoalAccountingSnapshot) any {
	if a.Accounting.Attempts != nil {
		return a
	}
	return struct {
		seam.GoalAccountingSnapshot
		Requests string `json:"requests"`
	}{a, "replaced: see the newest record of this completion"}
}
