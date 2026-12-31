package dag

import (
	"context"
	"errors"

	"github.com/jeffpierce/gormlin/internal/seam"
)

// TaskTitle returns the title of a task's spec in a run, "" when the run or
// the task is gone. Review attribution reads it to name a proposal's task.
func (s *Store) TaskTitle(_ context.Context, runID, taskID seam.OpaqueID) (string, error) {
	var notices []func()
	s.mu.Lock()
	defer func() {
		original := recover()
		s.mu.Unlock()
		defer func() {
			if original != nil {
				panic(original)
			}
		}()
		flushRunNotices(&notices)
	}()
	if err := s.loadLocked(&notices); err != nil {
		return "", err
	}
	r, ok := s.reg.runs[runID]
	if !ok {
		run, _, err := s.exactRun(runID)
		if err != nil {
			var typed seam.TypedError
			if errors.As(err, &typed) && typed.UnderlyingCause.Type == "run_missing" {
				return "", nil
			}
			return "", err
		}
		if t := run.task(taskID); t != nil {
			return t.Spec.Title, nil
		}
		return "", nil
	}
	for _, t := range r.tasks {
		if t.id == taskID {
			return t.title, nil
		}
	}
	return "", nil
}
