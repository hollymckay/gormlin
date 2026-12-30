package goals

import (
	"context"
	"slices"

	"github.com/jeffpierce/gormlin/internal/seam"
)

const (
	accountingList = "accounting"
	// requestsReplaced marks a usage record held without its requests, so that it does not read as a completion that
	// had none. It is never in the sidecar: a record is written before its requests are dropped.
	requestsReplaced = "replaced: see the newest record of this completion"
)

// dropReplacedRequests leaves the requests, and their ids in the breakdowns, out of every usage record that has a newer
// one of the same completion. Such a list is as long as the goal's requests (22 MB for 9,499 of them) and nothing in the
// program reads it. The record keeps its place, all totals, state, time and identity, and the sidecar keeps all of it.
// What it changes is copied first: readers may hold the old one.
func (h *goalHistory) dropReplacedRequests() {
	copied, newer := false, map[seam.OpaqueID]bool{}
	for i := len(h.Accounting) - 1; i >= 0; i-- {
		id := h.Accounting[i].CompletionReceiptID
		if newer[id] && holdsRequests(h.Accounting[i].Accounting) {
			if !copied {
				h.Accounting, copied = slices.Clone(h.Accounting), true
			}
			dropRequests(&h.Accounting[i])
		}
		newer[id] = true
	}
}

func dropRequests(r *seam.GoalAccountingSnapshot) {
	r.Requests, r.Accounting.Attempts = requestsReplaced, []seam.GoalAttemptAccounting{}
	r.Accounting.Breakdowns = slices.Clone(r.Accounting.Breakdowns)
	for j := range r.Accounting.Breakdowns {
		r.Accounting.Breakdowns[j].AttemptIDs = []seam.OpaqueID{}
	}
}

func holdsRequests(a seam.GoalAccountingView) bool {
	return len(a.Attempts) > 0 || slices.ContainsFunc(a.Breakdowns, func(b seam.GoalIdentityAccounting) bool { return len(b.AttemptIDs) > 0 })
}

// restoreNewestRequests reads the requests of a completion's newest usage record again when they were dropped while the
// sidecar was read: a later line can put another completion at the position of the record that was newer. It returns how
// many records it restored and how many are held without their requests.
func (h *goalHistory) restoreNewestRequests(ctx context.Context, path string, committed int64) (restored, without int, err error) {
	lost, newer := map[int]bool{}, map[seam.OpaqueID]bool{}
	for i := len(h.Accounting) - 1; i >= 0; i-- {
		r := h.Accounting[i]
		if r.Requests != "" && newer[r.CompletionReceiptID] {
			without++
		} else if r.Requests != "" {
			lost[i] = true
		}
		newer[r.CompletionReceiptID] = true
	}
	if len(lost) == 0 {
		return 0, without, nil
	}
	_, err = readSidecar(ctx, path, func(ln histLine, at int64) error {
		if ln.List != accountingList || at > committed || !lost[ln.Index] {
			return nil
		}
		return applyLine(h, ln)
	})
	return len(lost), without, err
}
