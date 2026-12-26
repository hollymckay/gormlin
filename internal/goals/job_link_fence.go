package goals

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/jeffpierce/gormlin/internal/jobfiles"
	"github.com/jeffpierce/gormlin/internal/seam"
)

// beginCommandJobLink makes an exact retained attempt and its goal link one
// owner operation for deletion verification. It deliberately keeps no lock
// across goal writes or their notification callbacks.
func (s *Store) beginCommandJobLink(ctx context.Context, target seam.JobTarget) (seam.JobRecord, func(), error) {
	files, err := s.jobs()
	if err != nil || files == nil {
		return seam.JobRecord{}, nil, fmt.Errorf("goal job link: jobs authority unavailable: %v", err)
	}
	finish, err := files.BeginOwnerOperation(ctx, string(target.JobID))
	if err != nil {
		return seam.JobRecord{}, nil, err
	}
	record, found, err := s.LookupCommandJob(ctx, target.JobID)
	if err != nil {
		finish()
		return seam.JobRecord{}, nil, err
	}
	if !found || record.JobTarget != target {
		finish()
		return seam.JobRecord{}, nil, fmt.Errorf("goal job link: retained command job %s does not match attempt %s", target.JobID, target.JobAttemptID)
	}
	if err = ctx.Err(); err != nil {
		finish()
		return seam.JobRecord{}, nil, err
	}
	return record, finish, nil
}

// LookupCommandJob reads the command record from either retained home, including
// when placement completed between a tag's running snapshot and its link.
func (s *Store) LookupCommandJob(ctx context.Context, id seam.OpaqueID) (seam.JobRecord, bool, error) {
	if err := ctx.Err(); err != nil {
		return seam.JobRecord{}, false, err
	}
	files, err := s.jobs()
	if err != nil {
		return seam.JobRecord{}, false, err
	}
	job, archived, err := files.ReadRetained(string(id))
	if jobfiles.IsMissing(err) {
		return seam.JobRecord{}, false, nil
	}
	if err != nil {
		return seam.JobRecord{}, false, err
	}
	if job.Kind != seam.GoalJobKindCommand {
		return seam.JobRecord{}, false, nil
	}
	var body struct {
		Record seam.JobRecord `json:"record"`
	}
	if err := json.Unmarshal(job.Body, &body); err != nil {
		return seam.JobRecord{}, false, fmt.Errorf("decode goal child command job %s: %w", id, err)
	}
	if body.Record.JobID != id || body.Record.JobAttemptID == "" {
		return seam.JobRecord{}, false, fmt.Errorf("goal child command job %s has an invalid target", id)
	}
	if archived {
		s.log.Debug("goal read archived command job", "module", "goals", "job_id", id, "job_attempt_id", body.Record.JobAttemptID, "state", body.Record.State)
	}
	return body.Record, true, nil
}
