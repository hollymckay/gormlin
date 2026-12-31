package conversation

import (
	"encoding/json"
	"fmt"

	"github.com/jeffpierce/gormlin/internal/jobfiles"
)

// LegacyRecoveryPending is the offline upgrade's classifier. The envelope
// alone cannot distinguish a completed turn of an open task or a captured
// result still awaiting its disposition from a finished assignment.
func LegacyRecoveryPending(job jobfiles.Job) (bool, error) {
	rec, err := decodeChildAssignment(job)
	if err != nil {
		return false, err
	}
	rec.collapseResultRows()
	return childRecoveryPending(job, rec), nil
}

func decodeChildAssignment(job jobfiles.Job) (childOriginRecord, error) {
	var rec childOriginRecord
	if err := json.Unmarshal(job.Body, &rec); err != nil {
		return rec, fmt.Errorf("decode child assignment %s: %w", job.ID, err)
	}
	if job.Kind != childJobKind || job.ID == "" || string(rec.Admission.WorkOriginID) != job.ID {
		return rec, fmt.Errorf("child assignment %s has a conflicting kind or origin", job.ID)
	}
	for _, r := range rec.Results {
		if r.ChildWorkOriginID != rec.Admission.WorkOriginID {
			return rec, fmt.Errorf("result names a different child in %s", job.ID)
		}
	}
	return rec, nil
}

// Also stamp running/held jobs: MarkInterrupted carries that bit through
// the state change. Settlement and the interrupted outcome are two writes;
// losing the process between them must not lose the second obligation.
func childRecoveryPending(job jobfiles.Job, rec childOriginRecord) bool {
	evidence, _ := startSettledBy(job, rec)
	return evidence == "" || evidence == RestartTaskOpen
}
