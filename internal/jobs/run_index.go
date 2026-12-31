package jobs

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"sort"
	"sync"
	"time"

	"github.com/jeffpierce/gormlin/internal/filestore"
	"github.com/jeffpierce/gormlin/internal/jobfiles"
	"github.com/jeffpierce/gormlin/internal/seam"
)

// Membership is immutable across command updates and moves. Only admission and
// confirmed deletion edit it. Serialize those edits across Store handles, not
// just under one Store.mu. No command history is held in memory between reads.
var runLocks [64]sync.Mutex

func lockRun(run seam.OpaqueID) func() {
	key := sha256.Sum256([]byte(run))
	mu := &runLocks[int(key[0])%len(runLocks)]
	mu.Lock()
	return mu.Unlock
}

type runMembers struct {
	Run    seam.OpaqueID    `json:"run_id"`
	Jobs   []seam.JobTarget `json:"jobs"`
	Digest string           `json:"digest"`
}

func (m runMembers) key(generation string) string {
	return fmt.Sprintf("%s/%x", generation, sha256.Sum256([]byte(m.Run)))
}

func (m runMembers) digest() (string, error) {
	m.Digest = ""
	raw, err := json.Marshal(m)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("%x", sha256.Sum256(raw)), nil
}

// Keep a separate presence marker even after the last delete. Without it,
// loss of a membership file would be indistinguishable from a run that
// never started a command. A crash creating either leaves the pair invalid.
func (m runMembers) save(files *filestore.Store, generation string) error {
	key := m.key(generation)
	if m.Digest == "" {
		if err := files.WriteJSON(key+".seen", m.Run); err != nil {
			return err
		}
	}
	digest, err := m.digest()
	if err != nil {
		return err
	}
	m.Digest = digest
	return files.WriteJSON(key+".json", m)
}

func readMembers(files *filestore.Store, generation string, run seam.OpaqueID) (runMembers, error) {
	key := runMembers{Run: run}.key(generation)
	var m runMembers
	var seen seam.OpaqueID
	markerErr := files.ReadJSON(key+".seen", &seen)
	err := files.ReadJSON(key+".json", &m)
	if errors.Is(err, os.ErrNotExist) && errors.Is(markerErr, os.ErrNotExist) {
		return runMembers{Run: run}, nil
	}
	if err != nil || markerErr != nil {
		return m, errors.Join(markerErr, err)
	}
	digest, err := m.digest()
	if err != nil {
		return m, err
	}
	if seen != run || m.Run != run || m.Digest != digest {
		return m, errors.New("command membership identity or checksum mismatch")
	}
	return m, nil
}

// saveNew runs under the job mutation and Store.mu. Persist the exact target
// BEFORE the envelope: even an uncertain create cannot leave an unlisted job.
// A crash in between leaves a visible, repairable failure, never empty evidence.
func (s *Store) saveNew(b body) error {
	up := b.Record.Producer.Upstream
	generation, err := runGeneration(s.files)
	if up == nil || up.RunID == "" {
		// Initialize before the first non-DAG command too. A legacy profile
		// needing offline preparation does not block unrelated commands.
		if err != nil {
			s.afterMutation(func() {
				s.log.Warn("command run index unavailable", "job_id", b.Record.JobID, "cause", err.Error(), "effect", "non-DAG command does not require membership")
			})
		}
		return s.writeBody(b, true, true, nil)
	}
	run := up.RunID
	target := b.Record.JobTarget
	unlock := lockRun(run)
	defer unlock()
	var m runMembers
	if err == nil {
		m, err = readMembers(s.files, generation, run)
	}
	if err == nil {
		for _, prior := range m.Jobs {
			if prior.JobID == target.JobID {
				return jobErr(seam.CodeJobConflict, "job identity is already indexed")
			}
		}
		m.Jobs = append(m.Jobs, target)
		err = m.save(s.files, generation)
	}
	if err != nil {
		s.afterMutation(func() {
			s.log.Error("command run membership not saved", "run_id", run, "job_id", target.JobID, "cause", err.Error(), "effect", "admission refused before publication")
		})
		return storeErr("save command run membership", err)
	}
	if err := s.writeBody(b, true, true, nil); err != nil {
		// Remove a reservation only on a definite negative. A failed write
		// may already have published the envelope.
		_, _, probe := s.jobs.ReadRetainedKindExact(Kind, string(target.JobID))
		if errors.Is(probe, jobfiles.ErrRetainedEnvelopeMissing) {
			m.Jobs = m.Jobs[:len(m.Jobs)-1]
			probe = m.save(s.files, generation)
		}
		s.afterMutation(func() {
			s.log.Warn("indexed command admission failed", "run_id", run, "job_id", target.JobID, "cause", err.Error(), "reconcile_error", probe)
		})
		return err
	}
	return nil
}

// JobDeleted is joblifecycle.DeletedSnapshotObserver. It runs only after
// physical deletion. A missing file at read time is NOT a delete receipt.
func (s *Store) JobDeleted(job jobfiles.Job) {
	b, err := decodeBody(job, seam.JobTarget{})
	var run seam.OpaqueID
	if err == nil {
		up := b.Record.Producer.Upstream
		if up == nil || up.RunID == "" {
			return
		}
		run = up.RunID
		err = s.removeRunMember(run, b.Record.JobTarget)
	}
	if err != nil {
		s.log.Warn("deleted command membership not cleared", "run_id", run, "job_id", job.ID, "cause", err.Error(), "effect", "run evidence may require --prepare-job-recovery")
	}
}

func (s *Store) removeRunMember(run seam.OpaqueID, target seam.JobTarget) error {
	unlock := lockRun(run)
	defer unlock()
	generation, err := runGeneration(s.files)
	if err != nil {
		return err
	}
	m, err := readMembers(s.files, generation, run)
	if err != nil {
		return err
	}
	for i, t := range m.Jobs {
		if t == target {
			m.Jobs = append(m.Jobs[:i], m.Jobs[i+1:]...)
			return m.save(s.files, generation)
		}
	}
	return fmt.Errorf("deleted command %s was not indexed", target.JobID)
}

// JobsForRun reads only the requested run, oldest first. A single unverified
// member prevents RefreshRunEvidence from certifying a partial export.
func (s *Store) JobsForRun(ctx context.Context, run seam.OpaqueID) ([]seam.JobRecord, error) {
	began := time.Now()
	if err := ctx.Err(); err != nil {
		return nil, runJobsIncomplete{err, -1}
	}
	m, err := s.runTargets(run)
	if err != nil {
		s.log.WarnContext(ctx, "command run membership unavailable", "run_id", run, "cause", err.Error(), "effect", "evidence incomplete; check --prepare-job-recovery")
		return nil, runJobsIncomplete{err, -1}
	}
	jobs := make([]seam.JobRecord, 0, len(m.Jobs))
	archived := 0
	for _, target := range m.Jobs {
		if err := ctx.Err(); err != nil {
			return nil, runJobsIncomplete{err, -1}
		}
		job, cold, err := s.jobs.ReadRetainedKindExact(Kind, string(target.JobID))
		var b body
		if err == nil {
			b, err = decodeBody(job, target)
		}
		if err == nil && (!validTarget(target) || b.Record.Producer.Upstream == nil || b.Record.Producer.Upstream.RunID != run) {
			err = errors.New("indexed command has inconsistent provenance")
		}
		if err != nil {
			s.log.WarnContext(ctx, "indexed command not verified", "run_id", run, "job_id", target.JobID, "job_attempt_id", target.JobAttemptID, "cause", err.Error(), "effect", "evidence incomplete; membership preserved")
			return nil, runJobsIncomplete{fmt.Errorf("run %s command %s: %w", run, target.JobID, err), len(m.Jobs)}
		}
		if cold {
			archived++
		}
		jobs = append(jobs, b.Record)
	}
	if err := ctx.Err(); err != nil {
		return nil, runJobsIncomplete{err, -1}
	}
	sort.Slice(jobs, func(i, j int) bool {
		if !jobs[i].CreatedAt.Equal(jobs[j].CreatedAt) {
			return jobs[i].CreatedAt.Before(jobs[j].CreatedAt)
		}
		return jobs[i].JobID < jobs[j].JobID
	})
	s.log.DebugContext(ctx, "command run membership read", "run_id", run, "jobs", len(jobs), "archived", archived, "elapsed_ms", time.Since(began).Milliseconds())
	return jobs, nil
}

func (s *Store) runTargets(run seam.OpaqueID) (runMembers, error) {
	unlock := lockRun(run)
	defer unlock()
	generation, err := runGeneration(s.files)
	if err != nil {
		return runMembers{}, err
	}
	return readMembers(s.files, generation, run)
}

type runJobsIncomplete struct {
	cause      error
	notReached int
}

func (e runJobsIncomplete) Error() string       { return e.cause.Error() }
func (e runJobsIncomplete) Unwrap() error       { return e.cause }
func (e runJobsIncomplete) JobsNotReached() int { return e.notReached }
