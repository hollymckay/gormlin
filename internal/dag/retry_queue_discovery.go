package dag

import (
	"errors"

	"github.com/jeffpierce/gormlin/internal/seam"
)

// PendingRetryKeys reads one exact active run without loading the DAG registry.
func (s *Store) PendingRetryKeys(runID seam.OpaqueID) ([]QueuedRetryKey, error) {
	run, _, err := s.exactRun(runID)
	if err != nil {
		var typed seam.TypedError
		if errors.As(err, &typed) && typed.UnderlyingCause.Type == "run_missing" {
			return nil, nil
		}
		return nil, err
	}
	return queuedRetryKeys(run), nil
}

// PublishedRetryKeys follows an already loaded run scan. Execution checks
// the exact envelope again, and a run removed since the scan has no keys.
func (s *Store) PublishedRetryKeys(runID seam.OpaqueID) []QueuedRetryKey {
	s.mu.Lock()
	defer s.mu.Unlock()
	run := s.reg.runs[runID]
	if run == nil {
		return nil
	}
	return append([]QueuedRetryKey(nil), run.retries...)
}

func queuedRetryKeys(run *runDoc) []QueuedRetryKey {
	var keys []QueuedRetryKey
	for _, task := range run.Tasks {
		if q := task.QueuedRetry; q != nil && q.Blocked == "" {
			keys = append(keys, QueuedRetryKey{RunID: run.RunID, TaskID: task.ID, CommandID: q.CommandID})
		}
	}
	return keys
}
