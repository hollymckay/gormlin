package review

import (
	"fmt"
	"slices"

	"github.com/jeffpierce/gormlin/internal/seam"
)

// letGo drops the file contents and diff rows of a proposal its run's review
// file holds; whole reads them back.
func (p *proposalRow) letGo() {
	if !p.onFile {
		p.Proposal, p.onFile = manifestOnly(p.Proposal), true
	}
}

// whole returns rows of one run with their file contents and diff rows, read
// from the run's review file. The rows in the book stay as they are, so the
// contents live only as long as the caller keeps them. The caller holds the
// book lock.
func (b *book) whole(rows ...*proposalRow) ([]*proposalRow, error) {
	out := slices.Clone(rows)
	var saved map[seam.OpaqueID]Proposal
	for i, row := range rows {
		if !row.onFile {
			continue
		}
		if saved == nil {
			var file runFile
			if err := b.readRun(string(row.Proposal.RunID), &file); err != nil {
				return nil, fmt.Errorf("review: run %s review file is unreadable: %w", row.Proposal.RunID, err)
			}
			saved = make(map[seam.OpaqueID]Proposal, len(file.Proposals))
			for _, kept := range file.Proposals {
				saved[kept.Proposal.ID] = kept.Proposal
			}
		}
		kept, ok := saved[row.Proposal.ID]
		if !ok {
			return nil, fmt.Errorf("review: run %s review file no longer holds proposal %s", row.Proposal.RunID, row.Proposal.ID)
		}
		full := *row
		full.Proposal.Snapshot, full.Proposal.RunSet, full.onFile = kept.Snapshot, kept.RunSet, false
		out[i] = &full
	}
	return out, nil
}

func (b *book) wholeProposal(row *proposalRow) (Proposal, error) {
	rows, err := b.whole(row)
	if err != nil {
		return Proposal{}, err
	}
	return rows[0].Proposal, nil
}
