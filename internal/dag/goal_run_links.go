package dag

import (
	"context"
	"errors"
	"fmt"
	"os"
	"sort"
	"sync"

	"github.com/jeffpierce/gormlin/internal/filestore"
	"github.com/jeffpierce/gormlin/internal/jobfiles"
	"github.com/jeffpierce/gormlin/internal/seam"
)

// The selected chat reads its current goal at startup, including recent runs.
// Never build the DAG history for that card. Reserve a pointer before submit
// or retag. An aborted write, later tag, archive or delete can leave a stale
// pointer, so verify the actual run before counting it toward the page.
type goalRunLink struct {
	ID       seam.OpaqueID `json:"id"`
	Sequence int64         `json:"sequence"`
}

var goalRunLocks [64]sync.Mutex

func goalRunPath(goal seam.OpaqueID) string {
	return "dag-recovery/goals/" + rawDigest([]byte(goal)) + ".json"
}

func readGoalLinks(files *filestore.Store, goal seam.OpaqueID) ([]goalRunLink, error) {
	var rows []goalRunLink
	err := files.ReadJSON(goalRunPath(goal), &rows)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	return rows, err
}

func linkGoalRun(files *filestore.Store, r *runDoc) error {
	if r.GoalID == "" {
		return nil
	}
	lock := &goalRunLocks[r.GoalID[0]%64]
	lock.Lock()
	defer lock.Unlock()
	rows, err := readGoalLinks(files, r.GoalID)
	if err != nil {
		return err
	}
	at := sort.Search(len(rows), func(i int) bool { return rows[i].Sequence <= r.Sequence })
	for i := at; i < len(rows) && rows[i].Sequence == r.Sequence; i++ {
		if rows[i].ID == r.RunID {
			return nil
		}
	}
	rows = append(rows, goalRunLink{})
	copy(rows[at+1:], rows[at:])
	rows[at] = goalRunLink{ID: r.RunID, Sequence: r.Sequence}
	return files.WriteJSON(goalRunPath(r.GoalID), rows)
}

func (s *Store) goalRunPage(ctx context.Context, goal seam.OpaqueID, limit int) ([]seam.GoalRunRef, bool, error) {
	jobs, err := s.jobs()
	if err != nil {
		return nil, false, err
	}
	rows, err := readGoalLinks(s.homes.Files, goal)
	if err != nil {
		return nil, false, err
	}
	var out []seam.GoalRunRef
	for _, link := range rows {
		if err := ctx.Err(); err != nil {
			return nil, false, err
		}
		job, archived, err := jobs.ReadRetainedKindExact(kindDAG, string(link.ID))
		if errors.Is(err, jobfiles.ErrRetainedEnvelopeMissing) {
			continue
		}
		if err != nil {
			return nil, false, err
		}
		if archived {
			continue
		}
		r, err := decodeRun(job)
		if err != nil {
			return nil, false, err
		}
		if r.GoalID != goal {
			continue
		}
		if r.Sequence != link.Sequence {
			return nil, false, fmt.Errorf("dag: run sequence mismatch for goal link %s", link.ID)
		}
		if len(out) == limit {
			return out, true, nil
		}
		out = append(out, seam.GoalRunRef{RunID: r.RunID, Title: r.Title, State: r.State, CreatedAt: parseTime(r.CreatedAt).UTC(), Tagged: r.GoalTagOperationID != ""})
	}
	return out, false, nil
}
