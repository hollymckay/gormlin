package jobfiles

import (
	"context"
	"fmt"
)

// ListRetainedStrict returns every job of kind ("" for all) in both homes. Unlike
// the display list it fails on unreadable data: callers using the result to enforce
// durable identity must not mistake a skipped file for absence. It is a retained
// scan (retained_scan.go): files are read outside the store lock, jobs of other
// kinds are read only as far as their envelope fields, and a write of any other
// job while it runs never fails it. A file that is damaged or whose identity does
// not match its name is the failure; its envelope fields are what is checked for
// a job of another kind.
func (s *Store) ListRetainedStrict(kind string) ([]Job, error) {
	var jobs []Job
	_, _, err := s.ScanRetainedKind(context.Background(), kind, func(e RetainedEntry) error {
		if e.Problem != "" {
			return RetainedProblemError(e)
		}
		if kind == "" || e.Job.Kind == kind {
			jobs = append(jobs, e.Job)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	sortJobs(jobs)
	return jobs, nil
}

// RetainedProblemError is the refusal a strict reader returns for a scanned entry that has a Problem: damaged
// retained evidence must never read as absence. Every strict reader of a scan uses it so their errors agree.
func RetainedProblemError(e RetainedEntry) error {
	name := e.ID
	if name == "" {
		name = "(invalid file name)"
	}
	return fmt.Errorf("jobfiles: retained envelope %s is %s: %w", name, e.Problem, e.Err)
}
