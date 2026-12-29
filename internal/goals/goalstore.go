package goals

import (
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jeffpierce/gormlin/internal/jobfiles"
	"github.com/jeffpierce/gormlin/internal/seam"
)

func (s *Store) jobs() (*jobfiles.Store, error) {
	if s == nil || s.homes == nil {
		return nil, fmt.Errorf("goals: authority unavailable")
	}
	return s.homes.Jobs, nil
}

// load reads one goal file. A missing goal is reported with its id. It takes no
// lock: jobfiles replaces the file whole and serializes that against its own
// reads, so a reader sees the goal before or after a write, never half of one
// (goal_locks.go). A writer calls it under the goal's lock (lockGoal, mutate),
// which is what keeps its load-change-save from interleaving with another
// writer of the same goal. Decoding works on the copy just read and touches no
// store state.
func (s *Store) load(id seam.OpaqueID) (*goal, error) {
	started := time.Now()
	job, err := s.readJob(id)
	if err != nil {
		return nil, err
	}
	g, err := s.decode(job, true)
	s.noteSlow("load", id, len(job.Body), time.Since(started))
	if err == nil {
		s.overlay(g)
	}
	return g, err
}

// readJob reads the goal's job file and checks it is a goal.
func (s *Store) readJob(id seam.OpaqueID) (jobfiles.Job, error) {
	jobs, err := s.jobs()
	if err != nil {
		return jobfiles.Job{}, err
	}
	job, err := jobs.Read(string(id))
	if err != nil {
		if jobfiles.IsMissing(err) {
			return jobfiles.Job{}, refuse(seam.CodeJobMissing, "goals: goal %s does not exist", id)
		}
		return jobfiles.Job{}, err
	}
	if job.Kind != KindGoal {
		return jobfiles.Job{}, refuse(seam.CodeJobMissing, "goals: job %s is a %s job, not a goal", id, job.Kind)
	}
	return job, nil
}

// unfinished is the working set for check-ins, execution and restart.
func (s *Store) unfinished() ([]*goal, error) {
	list, err := s.goalJobs()
	if err != nil {
		return nil, err
	}
	out := make([]*goal, 0, len(list))
	for _, job := range list {
		g, err := s.decode(job, true)
		if err != nil {
			return nil, err
		}
		s.overlay(g)
		out = append(out, g)
	}
	sortGoals(out)
	return out, nil
}

// A cross-goal query declares the columns it needs from finished goals.

func (s *Store) withLists(lists ...string) ([]*goal, error) {
	jobs, err := s.jobs()
	if err != nil {
		return nil, err
	}
	list, err := jobs.List(KindGoal)
	if err != nil {
		return nil, err
	}
	out := make([]*goal, 0, len(list))
	for _, job := range list {
		g, err := s.hist.selected(job, lists...)
		if err != nil {
			return nil, err
		}
		s.overlay(g)
		out = append(out, g)
	}
	sortGoals(out)
	return out, nil
}

// decode reads a goal file's body and lays the goal's history over it (history_entry.go). keep says whether the
// process remembers that history; a goal read from the archive is read and let go.
func (s *Store) decode(job jobfiles.Job, keep bool) (*goal, error) {
	g, err := decodeGoal(job)
	if err != nil {
		return nil, err
	}
	keep = keep && !goalEnded(g)
	if err = s.hist.attach(g, keep); err != nil {
		return nil, err
	}
	if keep && g.hist.isLegacy() {
		s.moveLegacyInBackground(g.id())
	}
	return g, nil
}

// save writes the goal: the history records that changed are appended to its sidecar and the small goal file
// is replaced, unless nothing changed (history_save.go). The caller holds the goal's lock (lockGoal), so no
// other writer of this goal runs at once. Its cost is the size of the change, not of the goal's history.
func (s *Store) save(g *goal) error {
	started := time.Now()
	jobs, err := s.jobs()
	if err != nil {
		return err
	}
	ended := goalEnded(g)
	pending := ended && g.pendingWork()
	queue := pendingFolder + "/" + string(g.id()) + ".json"
	if pending {
		if err = s.homes.Files.WriteJSON(queue, g.id()); err != nil {
			return err
		}
	}
	s.cache.writing.Add(1)
	out, err := s.hist.save(jobs, g)
	s.cache.writing.Add(-1)
	if err != nil {
		return err
	}
	if out.fileWritten {
		s.cache.put(g.read)
	}
	if ended {
		s.hist.mu.Lock()
		s.hist.byGoal[string(g.id())] = nil
		s.hist.mu.Unlock()
		if !pending {
			if err = s.homes.Files.Remove(queue); err != nil {
				s.logWarn("goal work queue removal failed", "goal_id", g.id(), "cause", err.Error())
			}
		}
	}
	id := g.id()
	if out.skipped {
		s.noteUnchangedSave(string(id))
		s.settleStaged(id, g.body.Memberships)
		return nil
	}
	if out.fileWritten {
		s.noteRewrite(string(id))
		s.written()
	}
	trigger := g.trigger
	if trigger == "" {
		trigger = "goal_write"
	}
	n := s.settleStaged(id, g.body.Memberships)
	if n > 0 {
		s.logEvent("goal usage attribution flushed", "goal_id", string(id), "attempts", n, "bytes", out.fileBytes, "history_bytes_appended", out.appended,
			"elapsed_ms", time.Since(started).Milliseconds(), "trigger", trigger)
	}
	s.logEvent("goal saved", "goal_id", string(id), "file_written", out.fileWritten, "file_bytes", out.fileBytes, "history_records", out.records,
		"history_bytes_appended", out.appended, "history_bytes", out.historyBytes, "usage_attempts_flushed", n, "trigger", trigger,
		"elapsed_ms", time.Since(started).Milliseconds())
	s.noteSlow("save", id, out.fileBytes+int(out.historyBytes), time.Since(started))
	return nil
}

// mutate is the single write path for an existing goal: load, change, save,
// all under that goal's lock so two writers of one goal never interleave and
// no other goal waits for it. site names the caller in the slow-lock line.
func (s *Store) mutate(id seam.OpaqueID, change func(*goal) error) error {
	defer s.lockGoal(id, savingCaller())()
	g, err := s.load(id)
	if err != nil {
		return err
	}
	if err = change(g); err != nil {
		return err
	}
	return s.save(g)
}

// findDecision locates a continuation decision by id across all goals. It is a
// lock-free scan: a caller that changes the goal it finds locks that goal and
// loads it again (decisions are only ever added, so the one found stays).
func (s *Store) findDecision(id seam.OpaqueID) (*goal, int, error) {
	goals, err := s.withLists("decisions")
	if err != nil {
		return nil, 0, err
	}
	for _, g := range goals {
		for i := range g.body.Decisions {
			if g.body.Decisions[i].DecisionID == id {
				return g, i, nil
			}
		}
	}
	return nil, 0, fmt.Errorf("goals: continuation decision %s does not exist", id)
}

// errNothingToSave is returned by a mutate callback that found the change
// already in the goal; mutate returns it without writing.
var errNothingToSave = errors.New("goals: nothing to save")

func jsonUnmarshal(text string, v any) error { return json.Unmarshal([]byte(text), v) }

func mustJSON(value any) string {
	data, _ := json.Marshal(value)
	return string(data)
}

func stamp(t time.Time) string { return t.UTC().Format(time.RFC3339Nano) }
