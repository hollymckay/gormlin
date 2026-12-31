package dag

import (
	"sort"

	"github.com/jeffpierce/gormlin/internal/seam"
)

// The last task can finish and leave the scheduler between two pushes. Keep
// one page of final counts, never a run body, so the announcer can still see
// the increase. Seed nothing from history, including on restore. Called under mu.
func (reg *registry) retainCompletion(run *runDoc) {
	if _, known := reg.finished[run.RunID]; !known && reg.runs[run.RunID] == nil {
		return
	}
	if reg.finished == nil {
		reg.finished = make(map[seam.OpaqueID]seam.DAGRunSummary)
	}
	reg.finished[run.RunID] = summarize(run)
	if len(reg.finished) > maxPage {
		oldest := run.RunID
		for id, row := range reg.finished {
			if row.Sequence < reg.finished[oldest].Sequence {
				oldest = id
			}
		}
		delete(reg.finished, oldest)
	}
}

// Notification readers need live holds plus recent progress. The scheduler
// never sees these retired summaries. An exact detail still reads its file.
func (s *Store) readSession(fn func([]*runRow) error) error {
	return s.readAll(func(rows []*runRow) error {
		for _, final := range s.reg.finished {
			rows = append(rows, &runRow{DAGRunSummary: final})
		}
		sort.Slice(rows, func(i, j int) bool { return rows[i].Sequence < rows[j].Sequence })
		return fn(rows)
	})
}
