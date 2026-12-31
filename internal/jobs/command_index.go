package jobs

import (
	"github.com/jeffpierce/gormlin/internal/jobfiles"
	"github.com/jeffpierce/gormlin/internal/seam"
)

// Job IDs, ordering and scope.
// Runtime delivery uses recovery envelopes, not this history index.
type commandRow struct {
	key      pageKey
	run      seam.OpaqueID
	terminal bool
	err      error
}

func commandHeader(b body) commandRow {
	row := commandRow{key: recordKey(&b.Record), terminal: b.Record.State == seam.JobTerminal}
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
