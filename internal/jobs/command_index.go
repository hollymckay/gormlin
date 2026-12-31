package jobs

import (
	"sort"

	"github.com/jeffpierce/gormlin/internal/jobfiles"
	"github.com/jeffpierce/gormlin/internal/seam"
)

// Job IDs, ordering, scope and the offline inbox upgrade's legacy flag.
// Runtime delivery uses recovery envelopes, not this history index.
type commandRow struct {
	key              pageKey
	run              seam.OpaqueID
	terminal, legacy bool
	err              error
}

func commandHeader(b body) commandRow {
	row := commandRow{key: recordKey(&b.Record), terminal: b.Record.State == seam.JobTerminal, legacy: legacyJobWake(b.Delivery)}
	if up := b.Record.Producer.Upstream; up != nil {
		row.run = up.RunID
	}
	return row
}

var indexedCommand = jobfiles.DeclareIndex(Kind, func(job jobfiles.Job) commandRow {
	b, err := decodeBody(job, seam.JobTarget{})
	if err != nil {
		return commandRow{err: err}
	}
	return commandHeader(b)
})

func (s *Store) commandSnapshot(snap *jobfiles.JobSnapshot) (commandRow, bool) {
	row := indexedCommand(snap)
	if row.err != nil {
		s.skipUnreadable(snap.Envelope().ID, row.err)
		return commandRow{}, false
	}
	return row, true
}

func (s *Store) commandRows() ([]commandRow, error) {
	snaps, err := s.jobs.ListSnapshots(Kind)
	if err != nil {
		return nil, storeErr("list job files", err)
	}
	rows := make([]commandRow, 0, len(snaps))
	for _, snap := range snaps {
		if row, ok := s.commandSnapshot(snap); ok {
			rows = append(rows, row)
		}
	}
	sort.Slice(rows, func(i, j int) bool { return pageBefore(rows[j].key, rows[i].key) })
	return rows, nil
}
