package conversation

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/jeffpierce/gormlin/internal/jobfiles"
	"github.com/jeffpierce/gormlin/internal/seam"
)

// retainedCloseoutResults lists the completed results of operation in the
// retained child job files. It walks the child kind's two homes once
// (retained_scan.go) and decodes each child file as it is visited, so it keeps
// the matches and never the inventory it read. A result row written twice is
// read as the one row it records; a file the app cannot read, or a child body
// it cannot decode, is a real failure with its cause, never absence. The
// caller sorts the matches it needs.
func (s *Store) retainedCloseoutResults(ctx context.Context, operation seam.OpaqueID) ([]seam.ChildResultObservation, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	var matches []seam.ChildResultObservation
	_, _, err := s.homes.Jobs.ScanRetainedKind(ctx, childJobKind, func(e jobfiles.RetainedEntry) error {
		if e.Problem != "" {
			// The strict refusal ListRetainedStrict returned: damaged evidence must never read as absence.
			return jobfiles.RetainedProblemError(e)
		}
		if e.Job.Kind != childJobKind {
			// A job of another kind placed in the child folders by hand is not a child row.
			return nil
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		var rec childOriginRecord
		if err := json.Unmarshal(e.Job.Body, &rec); err != nil {
			return fmt.Errorf("read retained child assignment %s: %w", e.Job.ID, err)
		}
		// A result written twice is read as the one result it records.
		rec.collapseResultRows()
		for _, obs := range rec.Results {
			if obs.Source.OperationID == operation && obs.Outcome == seam.OutcomeCompleted {
				matches = append(matches, obs)
			}
		}
		return nil
	})
	if err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return nil, ctxErr
		}
		return nil, fmt.Errorf("read retained child assignments: %w", err)
	}
	return matches, nil
}
