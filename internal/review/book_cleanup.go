package review

import (
	"errors"
	"fmt"
	"os"

	"github.com/jeffpierce/gormlin/internal/jobfiles"
	"github.com/jeffpierce/gormlin/internal/seam"
)

// The worktree pass can need a release decision even for a settled run. Keep
// only the fields this gate uses; a cleanup query must not hydrate history.
type cleanupRow struct {
	Principal string        `json:"principal_id"`
	Task      seam.OpaqueID `json:"task_id"`
	Attempt   seam.OpaqueID `json:"attempt_id"`
	ID        seam.OpaqueID `json:"proposal_id"`
	State     string        `json:"state"`
}

func cleanupRows(run string, rows []*proposalRow) []cleanupRow {
	out := []cleanupRow{}
	for _, row := range rows {
		p := row.Proposal
		if string(p.RunID) == run && p.Worktree != nil {
			out = append(out, cleanupRow{row.Principal, p.TaskID, p.AttemptID, p.ID, p.State})
		}
	}
	return out
}

func cleanupPath(run string) string { return chatFolder + "/cleanup/" + digest([]byte(run)) + ".json" }

func (b *book) writeCleanup(run string, file runFile) error {
	if chatRun(seam.OpaqueID(run)) {
		return nil
	}
	return b.files.WriteJSON(cleanupPath(run), cleanupRows(run, file.Proposals))
}

func (b *book) cleanup(run string) ([]cleanupRow, error) {
	if _, ok := b.runs[run]; ok || b.files == nil {
		return cleanupRows(run, b.proposals), nil
	}
	if b.pending[run].Recover {
		return nil, fmt.Errorf("review: run %s recovery outstanding", run)
	}
	var rows []cleanupRow
	err := b.files.ReadJSON(cleanupPath(run), &rows)
	if errors.Is(err, os.ErrNotExist) {
		// Normally no change was offered at all. A lost gate must not look
		// like permission to remove a checkout.
		err = b.jobs.WithSidecarPathReadOnly(run, jobfiles.ReviewExt, func(path string) error {
			_, e := os.Stat(path)
			return e
		})
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		if err != nil {
			return nil, err
		}
	}
	if err == nil && rows == nil {
		return nil, fmt.Errorf("review: missing release state for %s; use --prepare-job-recovery", run)
	}
	return rows, err
}
