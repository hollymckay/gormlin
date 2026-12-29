package goals

import (
	"context"
	"fmt"
	"sort"
	"time"

	"github.com/jeffpierce/gormlin/internal/jobfiles"
	"github.com/jeffpierce/gormlin/internal/seam"
)

// TagGoalChildJob adds a running command job to an active goal by a tag. The
// association is the child record the goal already keeps for a command job its
// own work started, so the job is outstanding goal work exactly like one: the
// boundary waits for it, its end wakes a parked goal, and Stop cancels it. A
// tagged record has no parent operation; TagOperationID names the tool call
// operation that added it. added is false when the job already was this
// goal's child. A job of another goal, or a goal that is not active, is
// refused with that cause.
func (s *Store) TagGoalChildJob(ctx context.Context, goalID seam.OpaqueID, job seam.JobTarget, operation seam.OpaqueID) (uint64, bool, error) {
	if goalID == "" || job.JobID == "" || job.JobAttemptID == "" || operation == "" {
		return 0, false, fmt.Errorf("goals: exact goal, command job and tagging operation required")
	}
	_, finish, err := s.beginCommandJobLink(ctx, job)
	if err != nil {
		return 0, false, err
	}
	defer finish()
	// The plain refusal for a job of another goal uses the ownership table; linkChildRecordRev decides the owner again
	// under the link lock and records the tag at the goal's revision as it is under the goal's own lock.
	if err := s.ensureAttributionIndex(ctx); err != nil {
		return 0, false, err
	}
	if owner, ok := s.originOwnerOf(job.JobID); ok && owner != goalID {
		if _, err := s.readJob(owner); !isMissingGoal(err) {
			if err != nil {
				return 0, false, err
			}
			return 0, false, refuse(seam.CodeJobConflict, "goals: command job %s already belongs to goal %s; a job belongs to one goal", job.JobID, owner)
		}
	}
	added, revision, err := s.linkChildRecordRev(ctx, goalID, childRecord{WorkOriginID: job.JobID, Kind: childKindJob, JobAttemptID: job.JobAttemptID,
		TagOperationID: operation}, true)
	return revision, added, err
}

// ChildJobRuns lists a goal's command job children for its view, adopted and
// tagged, each named by its job file's title (the command line it ran). A job
// whose file cannot be read keeps an empty title. Only this goal's own child
// jobs are read: listing every command job clones and decodes thousands of
// files to name a handful.
//
// Only the newest limit jobs are returned and only their files are opened; more
// says some were left out. The goal view shows the newest seam.MaxGoalRuns of
// its DAG runs and command jobs together, so a command job that makes that cut
// is always among the newest limit. Opening every child's file to title it cost
// ~1 s per read for a goal with 151 jobs, at two goal reads a second from the
// Board (Tue 2026-11-24, 0.1.544 'goal child jobs slow' total_ms 850-1050).
func (s *Store) ChildJobRuns(ctx context.Context, goalID seam.OpaqueID, limit int) ([]seam.GoalRunRef, bool, error) {
	if limit < 1 {
		return nil, false, fmt.Errorf("goals: child job list needs a positive limit")
	}
	started := time.Now()
	s.attr.mu.Lock()
	row, known := s.attr.rows[goalID]
	s.attr.mu.Unlock()
	if known && !row.commands {
		return nil, false, nil
	}
	job, err := s.readJob(goalID)
	if err != nil {
		return nil, false, err
	}
	g, err := s.selected(ctx, job, "children")
	if err != nil {
		return nil, false, err
	}
	loaded := time.Since(started)
	jobsOf := make([]childRecord, 0, len(g.body.Children))
	for _, c := range g.body.Children {
		if c.Kind == childKindJob {
			jobsOf = append(jobsOf, c)
		}
	}
	sort.SliceStable(jobsOf, func(a, b int) bool {
		if !jobsOf[a].LinkedAt.Equal(jobsOf[b].LinkedAt) {
			return jobsOf[a].LinkedAt.After(jobsOf[b].LinkedAt)
		}
		return jobsOf[a].WorkOriginID > jobsOf[b].WorkOriginID
	})
	more := len(jobsOf) > limit
	if more {
		jobsOf = jobsOf[:limit]
	}
	out := make([]seam.GoalRunRef, 0, len(jobsOf))
	filesRead := 0
	for _, c := range jobsOf {
		title, cached := s.titles.get(c.WorkOriginID)
		if !cached {
			title = s.commandJobTitle(goalID, c.WorkOriginID)
			filesRead++
		}
		out = append(out, seam.GoalRunRef{RunID: c.WorkOriginID, Title: title, State: childJobViewState(c.State),
			CreatedAt: c.LinkedAt, Kind: seam.GoalJobKindCommand, Tagged: c.TagOperationID != ""})
	}
	if total := time.Since(started); total >= slowGoalOp {
		s.logEvent("goal child jobs slow", "goal_id", goalID, "children", len(out), "left_out", more, "titles_read_from_files", filesRead,
			"load_ms", loaded.Milliseconds(), "total_ms", total.Milliseconds(), "effect", "the goal read waited for the child job titles")
	} else if filesRead > 0 {
		s.log.Debug("goal child job titles read", "module", "goals", "goal_id", goalID, "children", len(out), "titles_read_from_files", filesRead,
			"total_ms", total.Milliseconds(), "effect", "kept for this process; later goal reads name these jobs without opening their files")
	}
	return out, more, nil
}

// commandJobTitle reads one child command job's title by id. A file that is
// missing, not a command job or unreadable gives an empty title, with the
// cause logged unless the file is simply gone.
func (s *Store) commandJobTitle(goalID, jobID seam.OpaqueID) string {
	jobs, err := s.jobs()
	if err != nil {
		return ""
	}
	job, _, err := jobs.ReadRetained(string(jobID))
	switch {
	case err == nil && job.Kind == seam.GoalJobKindCommand:
		s.titles.put(jobID, job.Title)
		return job.Title
	case err == nil:
		s.logEvent("goal child job is not a command job", "goal_id", goalID, "job_id", jobID, "kind", job.Kind, "effect", "the goal's job is listed by id")
	case !jobfiles.IsMissing(err):
		s.logEvent("goal command job title not read", "goal_id", goalID, "job_id", jobID, "cause", err.Error(), "effect", "the goal's command job is listed by id")
	}
	return ""
}

// childJobViewState words a child record's state the way a Jobs run's is.
func childJobViewState(state string) string {
	switch state {
	case "outstanding":
		return "running"
	case "canceled":
		return "cancelled"
	}
	return state
}

// ActiveGoalChoices lists the principal's active goals, newest first, for the
// operator's add-to-goal picker.
func (s *Store) ActiveGoalChoices(ctx context.Context, principal seam.OpaqueID) ([]seam.JobGoalChoice, error) {
	goals, err := s.unfinished()
	if err != nil {
		return nil, err
	}
	out := []seam.JobGoalChoice{}
	for _, g := range goals {
		if g.body.PrincipalID == principal && g.body.State == seam.GoalActive {
			out = append(out, seam.JobGoalChoice{GoalID: g.id(), StandingAgentID: g.body.StandingAgentID, Objective: g.body.Spec.Objective, Revision: g.revision()})
		}
	}
	created := map[seam.OpaqueID]time.Time{}
	for _, g := range goals {
		created[g.id()] = g.job.CreatedAt
	}
	sort.Slice(out, func(i, j int) bool { return created[out[i].GoalID].After(created[out[j].GoalID]) })
	return out, nil
}
