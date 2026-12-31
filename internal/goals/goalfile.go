package goals

import (
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/jeffpierce/gormlin/internal/jobfiles"
	"github.com/jeffpierce/gormlin/internal/seam"
)

// KindGoal is the jobs-home kind of a goal file: jobs/goal/<goal id>.json.
const KindGoal = "goal"

// goalBody is one goal's state as the program works with it: the current state (what the goal file holds) and
// its history. The goal file is only the current state: the plan, state, blocker, crash-resume count and the
// length of the history sidecar it commits. The history (every specification revision, receipt, progress entry,
// continuation decision, child, usage membership and so on) is the embedded goalHistory, kept in the goal's
// append-only sidecar (history_lists.go). Every list only grows, and a record's position in its list is its
// stable place in history paging.
type goalBody struct {
	PlanOrigin      *seam.GoalPlanOrigin        `json:"plan_origin,omitempty"`
	PrincipalID     seam.OpaqueID               `json:"principal_id"`
	StandingAgentID seam.OpaqueID               `json:"standing_agent_id"`
	Original        seam.ConversationCoordinate `json:"original_target"`
	// MovedFrom lists the chats the goal was moved away from (move.go): a turn
	// still running in one of them hands the goal's next turn to its new chat.
	MovedFrom         []seam.OpaqueID   `json:"moved_from,omitempty"`
	AcceptedWorkStart seam.OpaqueID     `json:"accepted_work_start,omitempty"` // read from old goal files; no longer written
	Spec              seam.GoalSpec     `json:"spec"`
	State             seam.GoalState    `json:"state"`
	Blocker           *seam.GoalBlocker `json:"blocker,omitempty"`
	// CrashResume counts the automatic resumes after a crash (crash_resume.go).
	CrashResume          *crashResumeRecord `json:"crash_resume,omitempty"`
	StartupResumeReceipt seam.OpaqueID      `json:"startup_resume_receipt,omitempty"`
	// AcceptanceCommands preserves exact command payload identities for replay.
	AcceptanceCommands map[seam.OpaqueID]string `json:"efficiency_acceptance_commands,omitempty"`
	// HistoryBytes is the length of the history sidecar this file commits: lines past it belong to a save whose
	// goal file never landed (history_entry.go).
	HistoryBytes int64 `json:"history_bytes,omitempty"`

	goalHistory `json:"-"`
}

type specRecord struct {
	Revision  uint64         `json:"revision"`
	State     seam.GoalState `json:"state"`
	CreatedAt time.Time      `json:"created_at"`
	Spec      seam.GoalSpec  `json:"spec"`
}

type progressRecord struct {
	Revision uint64            `json:"revision"`
	Progress seam.GoalProgress `json:"progress"`
}

type recoveryRecord struct {
	DecisionID  seam.OpaqueID                            `json:"decision_id"`
	Observation seam.GoalContinuationRecoveryObservation `json:"observation"`
}

type membershipRecord struct {
	AttemptID    seam.OpaqueID `json:"attempt_id"`
	GoalRevision uint64        `json:"goal_revision"`
	WorkRole     string        `json:"work_role"`
	LinkedAt     time.Time     `json:"linked_at"`
	// OriginID and SourceOperationID are set when attribution recovery attributed the attempt: the child work origin and
	// the child operation whose usage it was. They are all that recovery's own record of an attributed attempt said that
	// a later correction needs (attribution_recovery_correction.go), so the attempt has no separate record.
	OriginID          seam.OpaqueID `json:"origin_id,omitempty"`
	SourceOperationID seam.OpaqueID `json:"source_operation_id,omitempty"`
}

type unallocatedRecord struct {
	AttemptID  seam.OpaqueID `json:"attempt_id"`
	Reason     string        `json:"reason"`
	ObservedAt time.Time     `json:"observed_at"`
}

type childRecord struct {
	WorkOriginID      seam.OpaqueID `json:"work_origin_id"`
	GoalRevision      uint64        `json:"goal_revision"`
	ParentOperationID seam.OpaqueID `json:"parent_operation_id,omitempty"`
	State             string        `json:"state"`
	LinkedAt          time.Time     `json:"linked_at"`
	ObservedAt        time.Time     `json:"observed_at,omitempty"`
	// Kind is empty for delegated conversation work and childKindJob for a
	// background command job, whose work origin is its job id.
	Kind         string        `json:"kind,omitempty"`
	JobAttemptID seam.OpaqueID `json:"job_attempt_id,omitempty"`
	// CancelCause is why the goal asked this child to stop while it was still
	// outstanding (goal_stopped, goal_completed).
	CancelCause string `json:"cancel_cause,omitempty"`
	// TagOperationID is the tool call operation that added a running command
	// job to the goal by a tag; such a link has no parent operation.
	TagOperationID seam.OpaqueID `json:"tag_operation_id,omitempty"`
	// JobWake is recorded atomically with a command child's terminal outcome.
	// Its absence on an older row means the continuation decision is unknown.
	JobWake *childJobWakeRecord `json:"job_wake,omitempty"`
	// ConversationIDs are the conversations this child's delegated work ran in
	// (child_conversation.go): a turn woken there later is the goal's work too.
	ConversationIDs []seam.OpaqueID `json:"conversation_ids,omitempty"`

	startedAt time.Time // when a command job started; read from its record while linking, not saved here
}

type childJobWakeRecord struct {
	GoalRevision uint64 `json:"goal_revision"`
	State        string `json:"state"`
	Reason       string `json:"reason,omitempty"`
}

// goal is one loaded goal file.
type goal struct {
	ownsMemberships bool // cloned before a repair adds provenance to an existing membership
	job             jobfiles.Job
	body            goalBody
	// read is the file as it was read from disk, or as it was last written;
	// a save that would write the same again is skipped.
	read jobfiles.Job
	// trigger names why a save that writes staged usage memberships was made (attribution_batch.go).
	trigger string
	// hist is the goal's history as the process remembers it (history_entry.go); nil for a goal not yet saved.
	hist   *cachedHistory
	disk   *historyDirectory // only for one history page of a finished goal
	layout *historyLayout    // immutable offsets of a terminal goal, shared with its index row
}

func (g *goal) id() seam.OpaqueID { return seam.OpaqueID(g.job.ID) }

// revision is the number of specification revisions: the goal's current
// revision is simply how many times its plan or state has been committed.
func (g *goal) revision() uint64 {
	if g.disk != nil {
		return uint64(len(g.disk.rows["specs"]))
	}
	return uint64(len(g.body.Specs))
}

// commitRevision appends the current spec and state as the next revision.
func (g *goal) commitRevision(at time.Time) uint64 {
	rev := g.revision() + 1
	g.body.Specs = append(g.body.Specs, specRecord{Revision: rev, State: g.body.State, CreatedAt: at, Spec: g.body.Spec})
	return rev
}

func (g *goal) specAt(revision uint64) (specRecord, bool) {
	if revision == 0 || revision > g.revision() {
		return specRecord{}, false
	}
	return g.body.Specs[revision-1], true
}

// workedAt reports whether the goal took work at that time and has only been
// paused or run out of budget since: work from then is still its own.
func (g *goal) workedAt(at time.Time) bool {
	if g.body.State == seam.GoalStopped || g.body.State == seam.GoalCompleted {
		return false
	}
	for i := len(g.body.Specs) - 1; i >= 0; i-- {
		if r := g.body.Specs[i]; !r.CreatedAt.After(at) {
			return !seam.GoalHoldsWork(r.State)
		}
	}
	return false
}

func decodeGoal(job jobfiles.Job) (*goal, error) {
	g := &goal{job: job, read: job}
	if err := json.Unmarshal(job.Body, &g.body); err != nil {
		return nil, fmt.Errorf("goals: goal file %s has an unreadable body: %w", job.ID, err)
	}
	return g, nil
}

// jobState maps a goal state onto the shared job envelope states. The body's
// own State stays authoritative for goals; the envelope is for listing, and
// only the goal's own save (or MarkInterruptedAtBoot) writes it.
func jobState(state seam.GoalState) string {
	switch state {
	case seam.GoalActive:
		return jobfiles.StateRunning
	case seam.GoalCompleted:
		return jobfiles.StateDone
	case seam.GoalStopped:
		return jobfiles.StateCancelled
	default:
		return jobfiles.StateHeld
	}
}

func goalTitle(objective string) string {
	title := strings.Join(strings.Fields(objective), " ")
	if r := []rune(title); len(r) > 80 {
		title = string(r[:80])
	}
	return title
}

func (g *goal) encode() (jobfiles.Job, error) {
	raw, err := json.Marshal(g.body)
	if err != nil {
		return jobfiles.Job{}, err
	}
	job := g.job
	job.Kind, job.Title, job.State, job.Body = KindGoal, goalTitle(g.body.Spec.Objective), jobState(g.body.State), raw
	job.RecoveryPending = g.pendingWork()&(oweCancellation|oweCommand) != 0
	job.Cause = ""
	if g.body.Blocker != nil {
		job.Cause = g.body.Blocker.Kind
	}
	job.Owner = jobfiles.Owner{ConversationID: string(g.body.Original.ConversationID), StandingAgentID: string(g.body.StandingAgentID)}
	return job, nil
}
