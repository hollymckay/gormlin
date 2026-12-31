package jobfiles

import (
	"context"
	"fmt"
	"log/slog"
	"time"
)

const (
	TrackedChildKind = "child"
	TrackedDAGKind   = "dag"
)

func isTerminalState(state string) bool {
	return state == StateDone || state == StateFailed || state == StateCancelled
}

// Interrupted is a terminal outcome for commands and DAG runs. A child
// interrupted by the host still needs its interrupted result until settlement.
func unfinished(job Job) bool {
	if job.State == StateInterrupted {
		switch job.Kind {
		case TrackedChildKind:
			return job.RecoveryPending
		case TrackedDAGKind, "command":
			return false
		}
	}
	return !isTerminalState(job.State)
}
func keptInSet(job Job) bool { return unfinished(job) || job.RecoveryPending }

// The disk set names candidates, never outcomes. Publish membership BEFORE a
// write can create work; withdraw it only AFTER the envelope says work ended.
// A crash in either gap costs one extra header read, not a scan or a lost job.
// The map includes other writers' reservations while they are outside mu.
type activeSetState struct {
	restore      func(Job) (bool, error)
	initial      *activeSetDoc // validated at Open; nil for a fresh home or after loading
	members      map[string]recoveryMember
	jobs         map[string]Job  // committed envelopes, no bodies
	uncertain    map[string]bool // a partial move/delete or an unreadable replacement
	finishedRuns map[string]Job  // this session's terminal events, never persisted
	dirty        bool            // a failed withdrawal leaves a safe extra candidate on disk
}

// ListActiveEnvelopes returns unfinished envelopes only, oldest first.
func (s *Store) ListActiveEnvelopes(kind string) ([]Job, error) { return s.listFromSet(kind, false) }

// ListRecoveryEnvelopes also includes terminal jobs with outstanding work.
// Neither view builds, waits for, or derives its contents from a history listing.
func (s *Store) ListRecoveryEnvelopes(kind string) ([]Job, error) { return s.listFromSet(kind, true) }

func (s *Store) listFromSet(kind string, recovery bool) ([]Job, error) {
	finish, err := s.beginUse()
	if err != nil {
		return nil, err
	}
	defer finish()
	s.mu.Lock()
	if err = s.ensureActiveSetLocked(); err != nil {
		s.mu.Unlock()
		return nil, err
	}
	var jobs []Job
	for _, job := range s.aset.jobs {
		if !(kind == "" && job.Kind != DAGReplayKind || kind == job.Kind) {
			continue
		}
		if recovery || unfinished(job) {
			jobs = append(jobs, job)
		}
	}
	s.mu.Unlock()
	sortJobs(jobs)
	return jobs, nil
}

func (s *Store) admitRecoveryLocked(job Job) error {
	if err := s.ensureActiveSetLocked(); err != nil {
		return err
	}
	if !keptInSet(job) {
		return nil
	}
	return s.reserveMemberLocked(job.ID, recoveryMember{Kind: job.Kind})
}

func (s *Store) reserveMemberLocked(id string, member recoveryMember) error {
	a := &s.aset
	if m, ok := a.members[id]; ok {
		if m.Kind != member.Kind {
			return fmt.Errorf("job %s already reserved for kind %s", id, m.Kind)
		}
		return nil
	}
	a.members[id] = member
	if err := s.saveMembersLocked(); err != nil {
		delete(a.members, id)
		return fmt.Errorf("reserve recovery for %s: %w", id, err)
	}
	return nil
}

func (s *Store) asetPutLocked(job Job) {
	a := &s.aset
	job.Body = nil
	if job.Kind == TrackedDAGKind {
		previous := a.jobs[job.ID]
		_, published := a.finishedRuns[job.ID]
		if (job.State == StateDone || job.State == StateFailed) && (published || previous.State == StateRunning || previous.State == StateHeld) {
			if a.finishedRuns == nil {
				a.finishedRuns = make(map[string]Job)
			}
			a.finishedRuns[job.ID] = job
		} else {
			delete(a.finishedRuns, job.ID)
		}
	}
	if a.jobs == nil {
		return
	}
	delete(a.uncertain, job.ID)
	if keptInSet(job) {
		a.jobs[job.ID] = job
		return
	}
	s.withdrawLocked(job.ID)
}

func (s *Store) asetRemoveLocked(id string) {
	delete(s.aset.finishedRuns, id)
	delete(s.aset.uncertain, id)
	s.withdrawLocked(id)
}

func (s *Store) withdrawLocked(id string) {
	a := &s.aset
	delete(a.jobs, id)
	if _, ok := a.members[id]; !ok {
		return
	}
	delete(a.members, id)
	if err := s.saveMembersLocked(); err != nil {
		s.logAsync(slog.LevelWarn, "jobs recovery withdrawal failed", "module", "jobs", "job_id", id, "cause", err.Error(), "effect", "the next open checks the extra candidate against its file")
	}
}

// A failed file operation invalidates only this ID, not unrelated jobs.
func (s *Store) uncertainRecoveryLocked(id string) {
	if _, ok := s.aset.members[id]; ok {
		if s.aset.uncertain == nil {
			s.aset.uncertain = make(map[string]bool)
		}
		s.aset.uncertain[id] = true
	}
}

// FlushActiveSet is a barrier for owners handing a profile to a new store.
// Membership changes are synchronous under mu. A failed removal is reported
// here too; it never invalidates the committed job.
func (s *Store) FlushActiveSet(wait time.Duration) error {
	deadline := time.Now().Add(wait)
	for {
		if s.mu.TryLock() {
			defer s.mu.Unlock()
			if s.aset.dirty {
				return fmt.Errorf("jobs: recovery membership not saved")
			}
			return nil
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("jobs: recovery barrier exceeded %s", wait)
		}
		time.Sleep(time.Millisecond)
	}
}

// A log handler may itself list jobs. Never call it under mu.
func (s *Store) logAsync(level slog.Level, msg string, args ...any) {
	go s.log.Log(context.Background(), level, msg, args...)
}
