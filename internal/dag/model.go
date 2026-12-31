package dag

import (
	"encoding/json"
	"time"

	"github.com/jeffpierce/gormlin/internal/gitworktree"
	"github.com/jeffpierce/gormlin/internal/seam"
)

// runDoc is one jobs/dag/<id>.json body. The Store
// is its single owner and rewrites it whole on each change. Scheduling and
// live worker state are not stored here.
type runDoc struct {
	EvidenceRevision   *int64                             `json:"evidence_revision,omitempty"`
	RunID              seam.OpaqueID                      `json:"run_id"`
	Sequence           int64                              `json:"sequence"`
	Principal          string                             `json:"principal"`
	Endpoint           seam.SurfaceEndpoint               `json:"endpoint"`
	AttachmentID       string                             `json:"attachment_id,omitempty"`
	AttachmentRevision int64                              `json:"attachment_revision,omitempty"`
	Parent             seam.ConversationCoordinate        `json:"parent"`
	OperatorGrant      *seam.OperatorGrantSnapshot        `json:"operator_grant,omitempty"`
	ParentBinding      dagSelection                       `json:"parent_binding"`
	DefinitionDigest   string                             `json:"definition_digest"`
	Definition         json.RawMessage                    `json:"definition"`
	Title              string                             `json:"title"`
	State              string                             `json:"state"`
	Revision           int64                              `json:"revision"`
	CreatedAt          string                             `json:"created_at"`
	EndedAt            string                             `json:"ended_at,omitempty"` // set when the run becomes completed/failed/cancelled, cleared if it reopens (refreshRunState)
	CallerOperationID  string                             `json:"caller_operation_id,omitempty"`
	CallerToolCallID   string                             `json:"caller_tool_call_id,omitempty"`
	GoalID             seam.OpaqueID                      `json:"goal_id,omitempty"`
	GoalRevision       uint64                             `json:"goal_revision,omitempty"`
	GoalTagOperationID string                             `json:"goal_tag_operation_id,omitempty"` // the tool call operation that tagged the running run with its goal; empty when submitted under it
	StopSequence       int64                              `json:"stop_sequence,omitempty"`
	StopRequested      bool                               `json:"stop_requested,omitempty"`
	Workspace          *seam.DAGRunWorkspace              `json:"workspace,omitempty"`
	Isolation          string                             `json:"isolation,omitempty"`     // "", "worktree" or "none": decided once at the first admission
	WorktreeBase       *gitworktree.Base                  `json:"worktree_base,omitempty"` // the run's base commit when Isolation is "worktree"
	Tasks              []*taskDoc                         `json:"tasks"`
	Edges              []edgeDoc                          `json:"edges"`
	Cancels            []*cancelDoc                       `json:"cancels,omitempty"`
	HoldWakes          []holdWake                         `json:"parent_notices,omitempty"` // what the parent is told about this run (hold_wake.go)
	Holds              []*holdDoc                         `json:"holds,omitempty"`
	Logs               []logDoc                           `json:"logs,omitempty"`
	NextLog            int64                              `json:"next_log"`
	Proposals          []json.RawMessage                  `json:"change_proposals,omitempty"`
	Publications       []json.RawMessage                  `json:"run_publications,omitempty"`
	LogExports         []seam.DAGLogExportReceipt         `json:"log_exports,omitempty"`      // published transition logs, oldest first, bounded
	LogExportIndex     bool                               `json:"log_export_index,omitempty"` // a durable sidecar exists, including when empty
	CreateReplay       *runCreateReplayMarker             `json:"create_replay,omitempty"`    // exact create evidence for an interrupted command completion
	ControlReplay      map[string]*runControlReplayMarker `json:"control_replay,omitempty"`   // exact control evidence in the same run write
}

type edgeDoc struct {
	Parent seam.OpaqueID `json:"parent"`
	Child  seam.OpaqueID `json:"child"`
}

type taskDoc struct {
	ID       seam.OpaqueID    `json:"id"`
	Key      string           `json:"key"`
	Spec     seam.DAGTaskSpec `json:"spec"`
	Binding  dagSelection     `json:"binding"`
	State    string           `json:"state"`
	Reason   string           `json:"reason,omitempty"`
	Current  seam.OpaqueID    `json:"current_attempt,omitempty"`
	Attempts []*attemptDoc    `json:"attempts,omitempty"`
	// Pending is a reviewer-ordered escalation not yet admitted as an attempt.
	Pending      *pendingEscalation `json:"pending_escalation,omitempty"`
	QueuedRetry  *queuedRetryDoc    `json:"queued_retry,omitempty"`
	RetryFailure string             `json:"retry_failure,omitempty"`
	// Retry is the book of automatic retries after transient provider failures (transient_retry.go).
	Retry         *transientRetryDoc `json:"transient_retry,omitempty"`
	MergeConflict *mergeConflictDoc  `json:"merge_conflict,omitempty"`
	// Salt the next hold with this receipt even if a refreshed fold was clean.
	LastMergeRefreshID seam.OpaqueID    `json:"last_merge_refresh_id,omitempty"`
	WorktreeHold       *worktreeHoldDoc `json:"worktree_hold,omitempty"` // the starts that failed to make their worktree
}

type attemptDoc struct {
	ID               seam.OpaqueID            `json:"id"`
	Ordinal          int                      `json:"ordinal"`
	State            string                   `json:"state"`
	WorkOriginID     seam.OpaqueID            `json:"work_origin_id,omitempty"`
	AdmissionAborted bool                     `json:"admission_aborted,omitempty"`
	AdmissionPending *seam.ChildCreateCommand `json:"admission_pending,omitempty"`
	Admission        *seam.ChildAdmission     `json:"admission,omitempty"`
	ChildReceiptID   seam.OpaqueID            `json:"child_receipt_id,omitempty"`
	ConfigRevision   uint64                   `json:"config_revision"`
	OperationID      string                   `json:"operation_id,omitempty"`
	CancelRequested  bool                     `json:"cancel_requested,omitempty"`
	CancelResponse   string                   `json:"cancel_response,omitempty"`
	Reason           string                   `json:"reason,omitempty"`
	CreatedAt        string                   `json:"created_at"`
	AdmittedAt       string                   `json:"admitted_at,omitempty"` // when attempt_admitted was logged; the dispatch-stall clock starts here
	Deps             []seam.DAGDependencyRef  `json:"deps,omitempty"`
	Results          []resultDoc              `json:"results,omitempty"`

	QueuedRetryCommandID seam.OpaqueID `json:"queued_retry_command_id,omitempty"`
	RetryChildEntered    bool          `json:"retry_child_entered,omitempty"`

	Worktree *worktreeDoc `json:"worktree,omitempty"`
	Reports  []reportDoc  `json:"reports,omitempty"`

	NativeRetry   *seam.DAGNativeAbandonRetryReceipt  `json:"native_abandon_retry,omitempty"`
	OrdinaryRetry *seam.DAGOrdinaryOrphanRetryReceipt `json:"ordinary_orphan_retry,omitempty"`

	Level      *int                       `json:"level,omitempty"`
	Verdict    *verdictDoc                `json:"review_verdict,omitempty"`
	Escalation *seam.DAGEscalationReceipt `json:"escalation,omitempty"`
	Operator   *seam.DAGOperatorReceipt   `json:"operator_ruling,omitempty"`
}

// worktreeDoc is the isolated checkout one attempt edits in.
type worktreeDoc struct {
	Path       string                         `json:"path"`
	Branch     string                         `json:"branch"`
	State      string                         `json:"state"` // active, offered, empty, offer_failed, cleanup_pending, removed, retained_dirty
	ProposalID seam.OpaqueID                  `json:"proposal_id,omitempty"`
	Error      string                         `json:"error,omitempty"`
	Cleanup    *seam.DAGWorktreeCleanupRecord `json:"cleanup_record,omitempty"`
	// StuckSince is when removing this checkout first failed (State cleanup_pending, Error the cause); the
	// sweep retries it each pass and logs ERROR only that first time (worktree_stuck.go).
	StuckSince string `json:"stuck_since,omitempty"`
	// StartCommit is the commit the branch was created at: the run base, or the
	// predecessors' code (gitworktree.ResolveStart). Empty in older runs, where
	// it was always the run base.
	StartCommit string `json:"start_commit,omitempty"`
}

// start is the commit the attempt's branch was created at.
func (w *worktreeDoc) start(run *runDoc) string {
	if w.StartCommit != "" || run.WorktreeBase == nil {
		return w.StartCommit
	}
	return run.WorktreeBase.Commit
}

// reportDoc is the attempt's task_complete report (kind completed, at most one)
// or one log_suggested entry.
type reportDoc struct {
	Sequence  int    `json:"sequence"`
	Kind      string `json:"kind"`
	Text      string `json:"text"`
	CreatedAt string `json:"created_at"`
}

type resultDoc struct {
	ResultID   seam.OpaqueID          `json:"result_id"`
	ReceiptID  seam.OpaqueID          `json:"receipt_id"`
	Sequence   int64                  `json:"sequence"`
	Source     seam.ChildResultSource `json:"source"`
	Outcome    string                 `json:"outcome"`
	ObservedAt string                 `json:"observed_at"`
	// Turn and Open are the result's seam.TaskTurn: the attempt's turn it ended,
	// and whether the task went on after it.
	Turn int  `json:"turn,omitempty"`
	Open bool `json:"open,omitempty"`
}

type cancelDoc struct {
	CommandID    seam.OpaqueID `json:"command_id"`
	TaskID       seam.OpaqueID `json:"task_id"`
	AttemptID    seam.OpaqueID `json:"attempt_id"`
	WorkOriginID seam.OpaqueID `json:"work_origin_id"`
	Response     string        `json:"response,omitempty"`
	CreatedAt    string        `json:"created_at"`
}

type logDoc struct {
	Sequence  int64  `json:"sequence"`
	TaskID    string `json:"task_id,omitempty"`
	AttemptID string `json:"attempt_id,omitempty"`
	Event     string `json:"event"`
	Reason    string `json:"reason,omitempty"`
	CreatedAt string `json:"created_at"`
	CommandID string `json:"command_id,omitempty"`
	ReceiptID string `json:"receipt_id,omitempty"`
	Outcome   string `json:"outcome,omitempty"`
}

// holdDoc is a worker's question to the operator and the project lead's reply to it.
type holdDoc struct {
	ID         seam.OpaqueID               `json:"id"`
	Sequence   int64                       `json:"sequence"`
	TaskID     seam.OpaqueID               `json:"task_id"`
	AttemptID  seam.OpaqueID               `json:"attempt_id"`
	OriginID   seam.OpaqueID               `json:"work_origin_id"`
	Operation  string                      `json:"operation_id"`
	ToolCallID string                      `json:"tool_call_id"`
	Standing   string                      `json:"standing_agent_id"`
	Config     uint64                      `json:"config_revision"`
	Child      seam.ConversationCoordinate `json:"child"`
	Question   string                      `json:"question"`
	Evidence   string                      `json:"evidence,omitempty"`
	Proposal   *seam.DAGHoldProposal       `json:"proposal,omitempty"`
	State      string                      `json:"state"`
	Generation int64                       `json:"generation"`
	CreatedAt  string                      `json:"created_at"`
	UpdatedAt  string                      `json:"updated_at"`
	Ruling     *rulingDoc                  `json:"ruling,omitempty"`
}

type rulingDoc struct {
	ID         seam.OpaqueID `json:"id"`
	ReceiptID  seam.OpaqueID `json:"receipt_id"`
	CommandID  seam.OpaqueID `json:"command_id"`
	Action     string        `json:"action"`
	Reply      string        `json:"reply,omitempty"`
	ProposalID seam.OpaqueID `json:"proposal_id,omitempty"`
	CreatedAt  string        `json:"created_at"`
	ReceivedAt string        `json:"received_at,omitempty"`
}

func (r *runDoc) task(id seam.OpaqueID) *taskDoc {
	for _, t := range r.Tasks {
		if t.ID == id {
			return t
		}
	}
	return nil
}

func (r *runDoc) attempt(id seam.OpaqueID) (*taskDoc, *attemptDoc) {
	for _, t := range r.Tasks {
		for _, a := range t.Attempts {
			if a.ID == id {
				return t, a
			}
		}
	}
	return nil, nil
}

func (r *runDoc) attemptByOrigin(origin seam.OpaqueID) (*taskDoc, *attemptDoc) {
	if origin == "" {
		return nil, nil
	}
	for _, t := range r.Tasks {
		for _, a := range t.Attempts {
			if a.WorkOriginID == origin {
				return t, a
			}
		}
	}
	return nil, nil
}

func (r *runDoc) currentAttempt(t *taskDoc) *attemptDoc {
	if t == nil || t.Current == "" {
		return nil
	}
	for _, a := range t.Attempts {
		if a.ID == t.Current {
			return a
		}
	}
	return nil
}

func (r *runDoc) hold(id seam.OpaqueID) *holdDoc {
	for _, h := range r.Holds {
		if h.ID == id {
			return h
		}
	}
	return nil
}

func (r *runDoc) touch() { r.Revision++ }

func parseTime(raw string) time.Time { t, _ := time.Parse(time.RFC3339Nano, raw); return t }

// pendingEscalation is the reviewer's order for the next attempt of a task.
type pendingEscalation struct {
	FromLevel         int           `json:"from_level"`
	MinLevel          int           `json:"min_level"`
	Reasons           string        `json:"reasons"`
	ReviewerTaskID    seam.OpaqueID `json:"reviewer_task_id"`
	ReviewerAttemptID seam.OpaqueID `json:"reviewer_attempt_id"`
	// Actor is "" (the reviewer's reject), or who ruled to order it: "operator" or "parent_agent".
	Actor string `json:"actor,omitempty"`
	// MemberIndex pins the retry to one pool member; Pinned retries the task's own pinned model. Both bypass the ladder.
	MemberIndex *int `json:"member_index,omitempty"`
	Pinned      bool `json:"pinned,omitempty"`
}

// verdictDoc is a reviewer attempt's structured verdict.
type verdictDoc struct {
	Decision          string        `json:"decision"`
	Reasons           string        `json:"reasons"`
	ReviewedTaskID    seam.OpaqueID `json:"reviewed_task_id"`
	ReviewedAttemptID seam.OpaqueID `json:"reviewed_attempt_id"`
	Outcome           string        `json:"outcome,omitempty"`
	OutcomeReason     string        `json:"outcome_reason,omitempty"`
	CreatedAt         string        `json:"created_at"`
}
