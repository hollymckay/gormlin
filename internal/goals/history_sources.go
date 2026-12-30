package goals

import (
	"encoding/json"
	"fmt"
	"strconv"

	"github.com/jeffpierce/gormlin/internal/seam"
)

// historyEntry is one record of a goal's history section. Its 1-based position
// in the (append-only) list is its stable place for paging.
type historyEntry struct {
	id       string
	at       string
	revision uint64
	payload  any
}

type goalHistorySource struct {
	section seam.GoalHistorySection
	list    string
	entries func(g *goal) []historyEntry
}

var goalHistorySources = []goalHistorySource{
	{seam.GoalHistorySpecs, "specs", func(g *goal) []historyEntry {
		out := make([]historyEntry, 0, len(g.body.Specs))
		for _, r := range g.body.Specs {
			out = append(out, historyEntry{strconv.FormatUint(r.Revision, 10), stamp(r.CreatedAt), r.Revision, r.Spec})
		}
		return out
	}},
	{seam.GoalHistoryReceipts, "receipts", func(g *goal) []historyEntry {
		out := make([]historyEntry, 0, len(g.body.Receipts))
		for _, r := range g.body.Receipts {
			out = append(out, historyEntry{string(r.ReceiptID), stamp(r.CreatedAt), r.Revision, r})
		}
		return out
	}},
	{seam.GoalHistoryProgress, "progress", func(g *goal) []historyEntry {
		out := make([]historyEntry, 0, len(g.body.Progress))
		for i, r := range g.body.Progress {
			out = append(out, historyEntry{strconv.Itoa(i + 1), stamp(r.Progress.ReportedAt), r.Revision, r.Progress})
		}
		return out
	}},
	{seam.GoalHistoryDecisions, "decisions", func(g *goal) []historyEntry {
		out := make([]historyEntry, 0, len(g.body.Decisions))
		for _, d := range g.body.Decisions {
			out = append(out, historyEntry{string(d.DecisionID), stamp(d.RecordedAt), d.GoalRevision, d})
		}
		return out
	}},
	{seam.GoalHistoryRecovery, "recovery", func(g *goal) []historyEntry {
		out := make([]historyEntry, 0, len(g.body.Recovery))
		for i, r := range g.body.Recovery {
			out = append(out, historyEntry{string(r.DecisionID) + "#" + strconv.Itoa(i+1), stamp(r.Observation.ObservedAt), 0, r.Observation})
		}
		return out
	}},
	{seam.GoalHistoryBudgets, "budgets", func(g *goal) []historyEntry {
		out := make([]historyEntry, 0, len(g.body.Budgets))
		for _, b := range g.body.Budgets {
			out = append(out, historyEntry{string(b.BudgetID) + "@" + stamp(b.ObservedAt), stamp(b.ObservedAt), 0, b})
		}
		return out
	}},
	{seam.GoalHistoryMemberships, "memberships", func(g *goal) []historyEntry {
		out := make([]historyEntry, 0, len(g.body.Memberships))
		for _, m := range g.body.Memberships {
			out = append(out, historyEntry{string(m.AttemptID), stamp(m.LinkedAt), m.GoalRevision, m})
		}
		return out
	}},
	{seam.GoalHistoryUnallocated, "unallocated", func(g *goal) []historyEntry {
		out := make([]historyEntry, 0, len(g.body.Unallocated))
		for _, u := range g.body.Unallocated {
			out = append(out, historyEntry{string(u.AttemptID), stamp(u.ObservedAt), 0, u})
		}
		return out
	}},
	{seam.GoalHistoryChildren, "children", func(g *goal) []historyEntry {
		out := make([]historyEntry, 0, len(g.body.Children))
		for _, c := range g.body.Children {
			out = append(out, historyEntry{string(c.WorkOriginID), stamp(c.LinkedAt), c.GoalRevision, c})
		}
		return out
	}},
	{seam.GoalHistoryCancels, "cancellations", func(g *goal) []historyEntry {
		out := make([]historyEntry, 0, len(g.body.Cancellations))
		for _, c := range g.body.Cancellations {
			out = append(out, historyEntry{string(c.OperationID), stamp(c.ObservedAt), 0, c})
		}
		return out
	}},
	{seam.GoalHistoryAccounting, "accounting", func(g *goal) []historyEntry {
		out := make([]historyEntry, 0, len(g.body.Accounting))
		for _, a := range g.body.Accounting {
			out = append(out, historyEntry{string(a.SnapshotID), stamp(a.CreatedAt), a.GoalRevision, a})
		}
		return out
	}},
}

func historySources(section seam.GoalHistorySection) ([]goalHistorySource, error) {
	if section == seam.GoalHistoryAll {
		var selected []goalHistorySource
		for _, kind := range seam.GoalHistorySections()[1:] {
			source, err := historySources(kind)
			if err != nil {
				return nil, err
			}
			selected = append(selected, source[0])
		}
		return selected, nil
	}
	for _, source := range goalHistorySources {
		if source.section == section {
			return []goalHistorySource{source}, nil
		}
	}
	return nil, fmt.Errorf("goals: unknown history section %q; use an available_sections value", section)
}

type goalHistoryRow struct {
	rowID  int64
	record seam.GoalHistoryRecord
}

// historyWatermark is the number of records a section has right now.
func historyWatermark(g *goal, source goalHistorySource) int64 {
	if g.disk != nil {
		n := len(g.disk.rows[source.list])
		if source.section == seam.GoalHistoryMemberships {
			n += len(g.disk.staged)
		}
		return int64(n)
	}
	return int64(len(source.entries(g)))
}

func historyPositionFor(g *goal, source goalHistorySource, upper, before, exact int64) int64 {
	top := min(upper, historyWatermark(g, source))
	if before != 0 {
		top = min(top, before-1)
	}
	if exact != 0 {
		if exact > top {
			return 0
		}
		return exact
	}
	return top
}

func readHistoryRow(g *goal, source goalHistorySource, pos int64) (*goalHistoryRow, error) {
	var entry historyEntry
	if g.disk != nil {
		var err error
		entry, err = g.disk.entry(source, pos)
		if err != nil {
			return nil, err
		}
	} else {
		entry = source.entries(g)[pos-1]
	}
	encoded, err := json.Marshal(entry.payload)
	if err != nil {
		return nil, fmt.Errorf("goals: %s record %s contains invalid saved JSON", source.section, entry.id)
	}
	row := goalHistoryRow{rowID: pos}
	row.record = seam.GoalHistoryRecord{Section: source.section, RecordID: entry.id, RecordedAt: entry.at, GoalRevision: entry.revision, JSON: encoded, TotalBytes: len(encoded), SHA256: historyDigest(encoded)}
	return &row, nil
}
