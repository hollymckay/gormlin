package jobfiles

import "strings"

// MarkInterrupted runs once at startup: a job still marked running or held
// has no live worker, so it becomes interrupted with the cause stated. Kinds
// whose envelope is a view of their own record (command, goal, dag) are skipped.
// It reads the unfinished jobs from the active set (ListActiveEnvelopes), so it
// does not read the jobs folder when the set's file is current; a job that is
// finished cannot be marked, so the set holds every job this pass can touch.
func (s *Store) MarkInterrupted() (int, error) {
	finish, err := s.beginUse()
	if err != nil {
		return 0, err
	}
	defer finish()
	jobs, err := s.ListActiveEnvelopes("")
	if err != nil {
		return 0, err
	}
	n := 0
	for _, job := range jobs {
		// A command job's envelope state is derived from its record by the
		// jobs store and its recovery pass settles it; a goal's is derived from
		// the goal body, which goals.MarkInterruptedAtBoot settles (a paused
		// goal stays paused). A DAG run's is written from its run doc, which
		// stays the authority for held and running runs (the DAG store settles
		// them and matches the envelope on load). None is rewritten here.
		if job.Kind == "command" || job.Kind == "goal" || job.Kind == "dag" || (job.State != StateRunning && job.State != StateHeld) {
			continue
		}
		// The listing carries no bodies; the rewrite needs this job whole.
		job, err := s.Read(job.ID)
		if IsMissing(err) {
			continue
		}
		if err != nil {
			return n, err
		}
		if job.State != StateRunning && job.State != StateHeld {
			continue
		}
		job.Cause = strings.TrimSpace("Gormlin stopped while this job was " + job.State + ". " + job.Cause)
		job.State = StateInterrupted
		if job.Kind == TrackedChildKind {
			job.RecoveryPending = true
		}
		if err := s.Write(job); err != nil {
			return n, err
		}
		n++
	}
	return n, nil
}
