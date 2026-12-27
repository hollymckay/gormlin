package dag

import (
	"context"
	"errors"
	"time"

	"github.com/jeffpierce/gormlin/internal/jobfiles"
	"github.com/jeffpierce/gormlin/internal/seam"
)

const reasonRetryQueued = "retry_queued"

type queuedRetryDoc struct {
	CommandID       seam.OpaqueID `json:"command_id"`
	SourceAttemptID seam.OpaqueID `json:"source_attempt_id"`
	AttemptID       seam.OpaqueID `json:"attempt_id"`
	ChildCommandID  seam.OpaqueID `json:"child_command_id"`
	By              ruler         `json:"by"`
	StopSequence    int64         `json:"stop_sequence"`
	ReviewerRerun   bool          `json:"reviewer_rerun,omitempty"`
	WaitForSource   bool          `json:"wait_for_source,omitempty"`
	QueuedAt        string        `json:"queued_at"`
	GitStarted      bool          `json:"git_started,omitempty"`
	Blocked         string        `json:"blocked,omitempty"`
	WorktreePath    string        `json:"worktree_path,omitempty"`
	WorktreeBranch  string        `json:"worktree_branch,omitempty"`
	WorktreeStart   string        `json:"worktree_start,omitempty"`
}

// QueuedRetryKey identifies a single public retry awaiting reservation.
type QueuedRetryKey struct {
	RunID, TaskID, CommandID seam.OpaqueID
}

// PlainRetry selects public Retry commands for queued execution.
func PlainRetry(cmd seam.DAGTaskCommand) bool {
	return cmd.PlainRetry()
}

// QueuePlainRetry acknowledges the durable request. Admission is owned by a
// separate caller and starts with the reserved IDs saved here.
func (s *Store) QueuePlainRetry(ctx context.Context, cmd seam.DAGTaskCommand) (out seam.DAGMutation, err error) {
	started := time.Now()
	if !PlainRetry(cmd) || autoRetryFrom(ctx) {
		return out, invalid("retry_not_plain", "Only an ordinary public Retry can be queued here.")
	}
	if err = validateControlStatic(cmd); err != nil {
		return out, err
	}
	var replay bool
	defer func() {
		log := s.replayLog()
		if err != nil {
			cause := diagnosticCause(err)
			var typed seam.TypedError
			if errors.As(err, &typed) && typed.UnderlyingCause.Type != "" {
				cause = typed.UnderlyingCause.Type
			}
			log.Info("DAG retry queue refused", "module", "dag", "run_id", cmd.RunID, "task_id", cmd.TaskID, "command_id", cmd.CommandID,
				"cause", cause, "elapsed_ms", time.Since(started).Milliseconds())
		} else {
			log.Info("DAG retry queued", "module", "dag", "receipt", true, "run_id", out.RunID, "task_id", out.TaskID, "command_id", out.CommandID,
				"attempt_id", out.AttemptID, "receipt_id", out.ReceiptID, "run_revision", out.Revision, "replay", replay, "elapsed_ms", time.Since(started).Milliseconds())
		}
	}()
	request, err := canonicalDAGControlRequest(cmd)
	if err != nil {
		return out, err
	}
	req := jobfiles.DAGReplayRequest{PrincipalID: string(cmd.Endpoint.PrincipalID), CommandID: string(cmd.CommandID),
		Operation: string(cmd.Action), RunID: string(cmd.RunID), CanonicalRequest: request}
	begin, err := s.findOrBeginReplay(ctx, req)
	if err != nil {
		return out, err
	}
	if !begin.Created {
		replay = true
		if begin.Record.Phase == "intent" {
			return s.reconcileControlReplay(ctx, begin, request, cmd.TaskID)
		}
		out, err = decodeReplayOutcome(begin.Record)
		if err == nil && !plainRetryReceiptMatches(out, cmd.TaskID) {
			return seam.DAGMutation{}, held("retry_replay_unconfirmed", "The saved command result does not confirm this retry.")
		}
		return out, err
	}
	out, err = s.acceptQueuedRetry(ctx, cmd, begin, request)
	if err != nil {
		var refusal preEffectControlRefusal
		if errors.As(err, &refusal) {
			s.finishControlRefusal(ctx, begin.Job, err)
		}
		return seam.DAGMutation{}, err
	}
	s.finishReplay(ctx, begin.Job, replayMutationOutcome(&out))
	return out, nil
}

// A retry_queued receipt without an attempt is a task that had none yet (acceptWorktreeRetry).
func plainRetryReceiptMatches(out seam.DAGMutation, taskID seam.OpaqueID) bool {
	return (out.Disposition == reasonRetryQueued || out.Disposition == "retried") && out.TaskID == taskID && (out.AttemptID != "" || out.Disposition == reasonRetryQueued) &&
		out.ReceiptID != "" && out.Revision > 0 && out.SchemaVersion == seam.DAGMutationSchema &&
		out.NativeAbandonRetry == nil && out.OrdinaryOrphanRetry == nil
}

func (s *Store) acceptQueuedRetryOnce(ctx context.Context, cmd seam.DAGTaskCommand, begin jobfiles.DAGReplayBegin, request []byte, moved *retrySourceMove) (seam.DAGMutation, error) {
	run, _, err := s.exactRun(cmd.RunID)
	if err != nil {
		return seam.DAGMutation{}, queueRetryRefusal(err)
	}
	if err = qualifyRunPrincipal(run.Principal, cmd.Endpoint.PrincipalID); err != nil {
		return seam.DAGMutation{}, err
	}
	by, allowed, err := s.retryRuler(ctx, run, cmd)
	if err != nil {
		return seam.DAGMutation{}, queueRetryRefusal(err)
	}
	if !allowed {
		return seam.DAGMutation{}, queueRetryRefusal(held("retry_not_parent", notYoursText))
	}
	if !run.StopRequested && heldForWorktree(run.task(cmd.TaskID)) {
		return s.acceptWorktreeRetry(ctx, cmd, begin, request, by, moved)
	}
	task, source, err := s.queuedRetrySource(run, cmd.TaskID)
	if err != nil {
		return seam.DAGMutation{}, queueRetryRefusal(err)
	}
	if run.StopRequested {
		if _, err = newRunReopen(run, task.ID, by); err != nil {
			return seam.DAGMutation{}, queueRetryRefusal(err)
		}
	}
	live, err := s.invocationActive(ctx, source.WorkOriginID)
	if err != nil {
		return seam.DAGMutation{}, queueRetryRefusal(err)
	}
	if live {
		return seam.DAGMutation{}, queueRetryRefusal(retrySourceLive())
	}

	by.Reason = s.boundRulingText(cmd.RunID, cmd.TaskID, string(cmd.Action), by.Reason)
	stop, _ := lastStop(run)
	stopSource := s.retryUndispatchedSource(run, task, source)
	queued := &queuedRetryDoc{CommandID: cmd.CommandID, SourceAttemptID: source.ID, AttemptID: seam.NewOpaqueID(),
		ChildCommandID: seam.NewOpaqueID(), By: by, WaitForSource: stopSource}
	if run.StopRequested {
		queued.StopSequence = stop
	}
	out := seam.DAGMutation{SchemaVersion: seam.DAGMutationSchema, CommandID: cmd.CommandID, ReceiptID: seam.NewOpaqueID(),
		RunID: cmd.RunID, TaskID: cmd.TaskID, AttemptID: queued.AttemptID, Disposition: reasonRetryQueued}
	writeStarted := time.Now()
	err = s.mutateRun(cmd.RunID, true, func(r *runDoc) error {
		if err := qualifyRunPrincipal(r.Principal, cmd.Endpoint.PrincipalID); err != nil {
			return err
		}
		t, a, err := s.queuedRetrySource(r, cmd.TaskID)
		if err != nil {
			return queueRetryRefusal(err)
		}
		currentStop, _ := lastStop(r)
		// The checks above (live child, reopen, stop source) were made on the read before
		// this write. If the task moved since, acceptQueuedRetry runs them again on the
		// current source instead of refusing the person's Retry.
		if r.StopRequested != run.StopRequested || currentStop != stop ||
			t.State != task.State || t.Reason != task.Reason || a.ID != source.ID || a.State != source.State ||
			a.WorkOriginID != source.WorkOriginID || a.CancelRequested != source.CancelRequested ||
			s.retryUndispatchedSource(r, t, a) != stopSource {
			*moved = retrySourceMove{priorAttemptID: source.ID, currentAttemptID: a.ID, priorState: source.State, currentState: a.State,
				stopChanged: r.StopRequested != run.StopRequested || currentStop != stop}
			return errRetrySourceMoved
		}
		if err := s.checkQueuedRetrySourceChild(a.WorkOriginID, stopSource); err != nil {
			return queueRetryRefusal(err)
		}
		if stopSource {
			stopStalledPredecessor(r, t.ID, a.ID)
		}
		queued.QueuedAt = now()
		r.StopSequence = currentStop
		t.QueuedRetry = queued
		refreshRunState(r)
		row := r.appendLog(reasonRetryQueued, string(t.ID), string(queued.AttemptID), reasonRetryQueued, "")
		row.CommandID, row.ReceiptID = string(cmd.CommandID), string(out.ReceiptID)
		r.touch()
		out.Revision = r.Revision
		marker := &runControlReplayMarker{IntentJobID: begin.Job.ID, IntentGeneration: begin.Record.Generation, PrincipalID: cmd.Endpoint.PrincipalID, CommandID: cmd.CommandID, Request: request}
		attachControlReplayMarker(context.WithValue(ctx, controlReplayKey{}, marker), r, out)
		return nil
	}, nil)
	if err == nil {
		s.replayLog().Debug("DAG retry queue saved", "module", "dag", "run_id", cmd.RunID, "task_id", cmd.TaskID, "command_id", cmd.CommandID,
			"source_attempt_id", queued.SourceAttemptID, "attempt_id", queued.AttemptID, "child_command_id", queued.ChildCommandID,
			"stop_sequence", queued.StopSequence, "source_stop_requested", stopSource, "write_ms", time.Since(writeStarted).Milliseconds())
	}
	return out, err
}

func (s *Store) queuedRetrySource(run *runDoc, taskID seam.OpaqueID) (*taskDoc, *attemptDoc, error) {
	t := run.task(taskID)
	if t == nil {
		return nil, nil, invalid("task_missing", "The DAG task does not exist.")
	}
	if t.QueuedRetry != nil {
		return nil, nil, held("retry_already_queued", "This task already has a queued Retry. Cancel it before sending a new Retry.")
	}
	if attemptBoundReached(t) {
		return nil, nil, s.refuseAtAttemptBound(run.RunID, t, seam.DAGActionRetry)
	}
	a, err := s.qualifiedQueuedRetrySource(run, t, true)
	return t, a, err
}

func (s *Store) qualifiedQueuedRetrySource(run *runDoc, t *taskDoc, allowUndispatched bool) (*attemptDoc, error) {
	a := run.currentAttempt(t)
	switch {
	case a == nil:
		return nil, invalid("attempt_missing", "That task has no saved attempt to retry.")
	case a.AdmissionPending != nil:
		return nil, held("admission_incomplete", "The prior child admission must settle before retry.")
	case a.State == "completed":
		return nil, held("retry_completed", "This task's attempt already completed; there is nothing to retry.")
	case !terminalAttempt(a.State) && !heldWithoutWork(run, a):
		if !allowUndispatched || !s.retryUndispatchedSource(run, t, a) {
			return nil, retrySourceLive()
		}
	}
	return a, nil
}

// The exact child read avoids the Jobs index. An archived child cannot be
// running, and older runs may have had their terminal child artifact removed.
func (s *Store) checkQueuedRetryChild(origin seam.OpaqueID) error {
	return s.checkQueuedRetrySourceChild(origin, false)
}

func (s *Store) checkQueuedRetrySourceChild(origin seam.OpaqueID, stopSource bool) error {
	if origin == "" {
		return nil
	}
	jobs, err := s.jobs()
	if err != nil {
		return err
	}
	job, err := jobs.ReadActiveExact(string(origin))
	if jobfiles.IsMissing(err) {
		return nil
	}
	if err != nil {
		return err
	}
	if job.Kind != jobfiles.TrackedChildKind {
		return conflict("retry_child_identity", "The prior child's saved envelope has the wrong kind.")
	}
	if stopSource && job.State == jobfiles.StateRunning {
		return nil // The queue write also requests a stop of this exact old origin.
	}
	switch job.State {
	case jobfiles.StateDone, jobfiles.StateFailed, jobfiles.StateCancelled, jobfiles.StateInterrupted, jobfiles.StateHeld:
		return nil
	default:
		return retrySourceLive()
	}
}

func discardQueuedRetry(r *runDoc, task *taskDoc, commandID, receiptID seam.OpaqueID, cause string) {
	queued := task.QueuedRetry
	clearQueuedRetry(r, task)
	row := r.appendLog("retry_queue_discarded", string(task.ID), string(queued.AttemptID), cause, "")
	row.CommandID, row.ReceiptID = string(commandID), string(receiptID)
}

func clearQueuedRetry(r *runDoc, task *taskDoc) {
	queued := task.QueuedRetry
	task.QueuedRetry = nil
	if queued.WaitForSource {
		if source := r.currentAttempt(task); source != nil && source.ID == queued.SourceAttemptID && terminalAttempt(source.State) {
			task.State, task.Reason = source.State, source.Reason
		}
	}
}

func retrySourceLive() error {
	return held("retry_attempt_live", "The prior attempt or child has not settled. Cancel it first, or retry it after it ends.")
}

func queueRetryRefusal(err error) error {
	var typed seam.TypedError
	if errors.As(err, &typed) {
		return preEffectControlRefusal{typed}
	}
	return err
}
