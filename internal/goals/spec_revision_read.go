package goals

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"

	"github.com/jeffpierce/gormlin/internal/seam"
)

// ReadGoalSpecRevision reads the exact specification retained when this
// revision was accepted. It does not substitute the current specification.
func (s *Store) ReadGoalSpecRevision(ctx context.Context, principal, goalID seam.OpaqueID, revision uint64) (seam.GoalSpecRevision, error) {
	if s == nil || s.homes == nil || goalID == "" || revision == 0 {
		return seam.GoalSpecRevision{}, fmt.Errorf("goals: goal and revision required")
	}
	g, err := s.loadForUpdate(goalID)
	if err != nil {
		return seam.GoalSpecRevision{}, err
	}
	record, ok := g.specAt(revision)
	if !ok {
		return seam.GoalSpecRevision{}, fmt.Errorf("goals: exact specification revision is unavailable")
	}
	raw, err := json.Marshal(record.Spec)
	if err != nil {
		return seam.GoalSpecRevision{}, err
	}
	digest := sha256.Sum256(raw)
	spec := record.Spec
	normalizeSpecContent(&spec)
	return seam.GoalSpecRevision{GoalID: goalID, Revision: revision, SpecDigest: hex.EncodeToString(digest[:]), Spec: spec}, nil
}

var _ seam.GoalSpecRevisionReader = (*Store)(nil)
