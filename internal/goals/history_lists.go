package goals

import (
	"encoding/json"
	"fmt"
	"hash/fnv"

	"github.com/jeffpierce/gormlin/internal/seam"
)

// goalHistory is a goal's history: every record the goal has accumulated. It is NOT part of the goal file
// (goalBody embeds it with json:"-"); it lives in the goal's append-only sidecar, jobs/goal/<id>.history, one JSON
// line per record (history_file.go). The json tags are the layout older goal files used when the history sat
// inside the file; they are read once, to move that history to the sidecar (history_migrate.go).
type goalHistory struct {
	Specs         []specRecord                       `json:"specs"`
	Receipts      []seam.GoalReceipt                 `json:"receipts"`
	Progress      []progressRecord                   `json:"progress"`
	Decisions     []seam.GoalContinuationDecision    `json:"decisions"`
	Recovery      []recoveryRecord                   `json:"recovery,omitempty"`
	Budgets       []seam.GoalBudgetObservation       `json:"budgets,omitempty"`
	Memberships   []membershipRecord                 `json:"memberships,omitempty"`
	Unallocated   []unallocatedRecord                `json:"unallocated,omitempty"`
	Children      []childRecord                      `json:"children,omitempty"`
	Cancellations []seam.GoalCancellationObservation `json:"cancellations,omitempty"`
	Accounting    []seam.GoalAccountingSnapshot      `json:"accounting,omitempty"`
	// Repairs holds only the recovery observations that are not an attributed usage attempt: an attributed
	// attempt is its membership (see membershipRecord.OriginID).
	Repairs     []seam.GoalUsageAttributionRepair    `json:"repairs,omitempty"`
	Acceptances []seam.GoalEfficiencyAcceptanceEvent `json:"efficiency_acceptances,omitempty"`
	// Assessments are the efficiency assessments computed for this goal, kept as produced so a later history
	// read returns the same id, time and numbers.
	Assessments []seam.GoalEfficiencyAssessment `json:"efficiency_assessments,omitempty"`
}

// histLine is one line of the sidecar: record Index of list List. A later line for the same list and index
// replaces the earlier one (a record that changed in place is appended again, never rewritten).
type histLine struct {
	List  string          `json:"l"`
	Index int             `json:"i"`
	Rec   json.RawMessage `json:"r"`
}

// histList describes how one list of the history is stored. The table below is the only place the lists are named.
type histList struct {
	name string
	// mutable lists hold records that change after they are appended (a child's state, a receipt's
	// cancellation); a save compares each record with what was last written. The other lists only grow, so a
	// save writes the records past the count already written.
	mutable bool
	// fact lists hold a record that stands on its own, whatever else the goal's state did: a usage membership.
	// A fact line past the goal file's recorded sidecar length is kept when the goal is loaded; any other line
	// there belongs to a save whose goal file never landed and is dropped (history_entry.go).
	fact   bool
	count  func(*goalHistory) int
	record func(*goalHistory, int) any
	put    func(*goalHistory, int, []byte) error
	// share copies the list from src into dst for a reader: an append-only list is shared with its capacity
	// cut to its length (an append reallocates), a mutable list is copied so an in-place change stays private.
	share func(dst, src *goalHistory)
}

func listOf[T any](name string, mutable, fact bool, field func(*goalHistory) *[]T) histList {
	return histList{
		name: name, mutable: mutable, fact: fact,
		count:  func(h *goalHistory) int { return len(*field(h)) },
		record: func(h *goalHistory, i int) any { return (*field(h))[i] },
		put: func(h *goalHistory, i int, raw []byte) error {
			var rec T
			if err := json.Unmarshal(raw, &rec); err != nil {
				return err
			}
			list := field(h)
			switch {
			case i == len(*list):
				*list = append(*list, rec)
			case i >= 0 && i < len(*list):
				(*list)[i] = rec
			default:
				return fmt.Errorf("record %d follows %d records", i, len(*list))
			}
			return nil
		},
		share: func(dst, src *goalHistory) {
			from := *field(src)
			if mutable {
				*field(dst) = append([]T(nil), from...)
				return
			}
			*field(dst) = from[:len(from):len(from)]
		},
	}
}

var histLists = []histList{
	listOf("specs", false, false, func(h *goalHistory) *[]specRecord { return &h.Specs }),
	listOf("receipts", true, false, func(h *goalHistory) *[]seam.GoalReceipt { return &h.Receipts }),
	listOf("progress", false, false, func(h *goalHistory) *[]progressRecord { return &h.Progress }),
	listOf("decisions", true, false, func(h *goalHistory) *[]seam.GoalContinuationDecision { return &h.Decisions }),
	listOf("recovery", false, false, func(h *goalHistory) *[]recoveryRecord { return &h.Recovery }),
	listOf("budgets", false, false, func(h *goalHistory) *[]seam.GoalBudgetObservation { return &h.Budgets }),
	listOf("memberships", false, true, func(h *goalHistory) *[]membershipRecord { return &h.Memberships }),
	listOf("unallocated", false, false, func(h *goalHistory) *[]unallocatedRecord { return &h.Unallocated }),
	listOf("children", true, false, func(h *goalHistory) *[]childRecord { return &h.Children }),
	listOf("cancellations", true, false, func(h *goalHistory) *[]seam.GoalCancellationObservation { return &h.Cancellations }),
	listOf(accountingList, false, false, func(h *goalHistory) *[]seam.GoalAccountingSnapshot { return &h.Accounting }),
	listOf("repairs", false, false, func(h *goalHistory) *[]seam.GoalUsageAttributionRepair { return &h.Repairs }),
	listOf("efficiency_acceptances", false, false, func(h *goalHistory) *[]seam.GoalEfficiencyAcceptanceEvent { return &h.Acceptances }),
	listOf("efficiency_assessments", false, false, func(h *goalHistory) *[]seam.GoalEfficiencyAssessment { return &h.Assessments }),
}

func histListNamed(name string) (histList, bool) {
	for _, l := range histLists {
		if l.name == name {
			return l, true
		}
	}
	return histList{}, false
}

// share copies every list of src into a reader's goalHistory.
func (src *goalHistory) share() goalHistory {
	var dst goalHistory
	for _, l := range histLists {
		l.share(&dst, src)
	}
	return dst
}

func (h *goalHistory) records() int {
	n := 0
	for _, l := range histLists {
		n += l.count(h)
	}
	return n
}

// recordHash identifies one record's JSON, to tell whether a mutable record changed since it was written.
func recordHash(raw []byte) uint64 {
	f := fnv.New64a()
	_, _ = f.Write(raw)
	return f.Sum64()
}
