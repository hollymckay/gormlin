package conversation

import (
	"context"

	"github.com/jeffpierce/gormlin/internal/seam"
)

// ReadJobResultChildParent answers from the child's saved assignment: a
// retained result is its end, and an assignment without one is still running.
// The parent's own operation and the result's saved operation are not
// compared: the child file names the parent's work, and a retained result is
// the end state the outbox needs.
func (s *Store) ReadJobResultChildParent(ctx context.Context, origin, _ seam.OpaqueID) (seam.JobResultParentStatus, bool, error) {
	if err := ctx.Err(); err != nil {
		return seam.JobResultParentStatus{}, false, err
	}
	record, found, err := s.childOrigin(origin)
	if err != nil || !found {
		return seam.JobResultParentStatus{}, found, err
	}
	if len(record.Results) == 0 {
		record.Results, err = s.childResultsOf(origin)
		if err != nil {
			return seam.JobResultParentStatus{}, false, err
		}
	}
	if len(record.Results) > 0 {
		return seam.JobResultParentStatus{State: seam.JobResultParentEnded, EvidenceSource: "child_result", WorkOriginID: origin}, true, nil
	}
	return seam.JobResultParentStatus{State: seam.JobResultParentActive, EvidenceSource: "child_assignment_active", WorkOriginID: origin}, true, nil
}
