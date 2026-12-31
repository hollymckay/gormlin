package conversation

import (
	"errors"
	"fmt"
	"math"
	"os"

	"github.com/jeffpierce/gormlin/internal/filestore"
)

// The exclusive upgrade seeds these marks from active AND archived jobs.
// Reserve before capture so a crash can leave a gap, never reuse a sequence.
// No pending page or boot-time interruption needs to read retained history.
type childSequenceMarks struct {
	Version  int             `json:"version"`
	Shards   map[string]bool `json:"shards"`
	Results  int64           `json:"results"`
	Refusals int64           `json:"refusals"`
}

const childSequenceFile = "child-history.json"

// The marks also name the shards a writer has committed. A missing shard
// must not look like an absent command or an empty refusal page. Losing the
// marks in a populated directory must not restart the sequence at zero.
func childSequenceFloor(files *filestore.Store) (childSequenceMarks, error) {
	var floor childSequenceMarks
	err := files.ReadJSON(childSequenceFile, &floor)
	if errors.Is(err, os.ErrNotExist) {
		names, listErr := files.List(childHistoryDir, ".json")
		if listErr != nil {
			return floor, listErr
		}
		if len(names) == 0 {
			return childSequenceMarks{Version: 1, Shards: map[string]bool{}}, nil
		}
	}
	if err != nil {
		return floor, fmt.Errorf("read child history marks: %w", err)
	}
	if floor.Version != 1 || floor.Shards == nil || floor.Results < 0 || floor.Refusals < 0 {
		return floor, fmt.Errorf("invalid child history marks; prepare job recovery offline")
	}
	return floor, nil
}

// Called under childCloseoutMu for results, childJobMu for refusals. The
// two counters share a file but have independent ordering and exhaustion.
func (s *Store) reserveChildSequence(high int64, refusal bool) (first, last int64, err error) {
	childHistoryMu.Lock()
	defer childHistoryMu.Unlock()
	marks, err := childSequenceFloor(s.homes.Files)
	if err != nil {
		return 0, 0, err
	}
	mark := &marks.Results
	if refusal {
		mark = &marks.Refusals
	}
	high = max(*mark, high)
	if high == math.MaxInt64 {
		return 0, 0, fmt.Errorf("child sequence exhausted (refusal=%t)", refusal)
	}
	*mark = high + min(int64(64), math.MaxInt64-high)
	if err := s.homes.Files.WriteJSON(childSequenceFile, marks); err != nil {
		return 0, 0, err
	}
	return high + 1, *mark, nil
}
