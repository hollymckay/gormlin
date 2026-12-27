package dag

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"

	"github.com/jeffpierce/gormlin/internal/jobfiles"
	"github.com/jeffpierce/gormlin/internal/seam"
)

type controlReplayKey struct{}

func controlReplayFromContext(ctx context.Context) *runControlReplayMarker {
	marker, _ := ctx.Value(controlReplayKey{}).(*runControlReplayMarker)
	return marker
}

func attachControlReplayMarker(ctx context.Context, run *runDoc, result seam.DAGMutation) {
	marker := controlReplayFromContext(ctx)
	if marker == nil || marker.IntentJobID == "" {
		return
	}
	marker.Result = result
	marker.RecoveryActor = mutationRecoveryActor(result)
	if run.ControlReplay == nil {
		run.ControlReplay = make(map[string]*runControlReplayMarker)
	}
	run.ControlReplay[marker.IntentJobID] = marker
}

// preEffectControlRefusal names an authenticated target refusal that is
// proven to precede any DAG mutation or external effect.
type preEffectControlRefusal struct{ cause seam.TypedError }

func (e preEffectControlRefusal) Error() string { return e.cause.Error() }
func (e preEffectControlRefusal) Unwrap() error { return e.cause }

// This wrapper is used only at the original lock-acquisition branch, before
// the control callback, run writer, child admission, or worktree can start.
type controlNotStarted struct{ cause error }

func (e controlNotStarted) Error() string { return e.cause.Error() }
func (e controlNotStarted) Unwrap() error { return e.cause }

// qualifyControlTarget checks that the run exists and belongs to the caller's
// principal, before any effect. A run that is not the
// caller's is reported as missing.
func (s *Store) qualifyControlTarget(ctx context.Context, cmd seam.DAGTaskCommand) error {
	var principal string
	if err := s.admissionRead(ctx, cmd.RunID, func(r *runDoc) error { principal = r.Principal; return nil }); err != nil {
		var typedErr seam.TypedError
		if errors.As(err, &typedErr) && typedErr.UnderlyingCause.Type == "run_missing" {
			return preEffectControlRefusal{typedErr}
		}
		return err
	}
	return qualifyRunPrincipal(principal, cmd.Endpoint.PrincipalID)
}

func qualifyRunPrincipal(runPrincipal string, principal seam.OpaqueID) error {
	if runPrincipal == "" || runPrincipal != string(principal) {
		return preEffectControlRefusal{invalid("run_missing", "The DAG run does not exist.").(seam.TypedError)}
	}
	return nil
}

// controlDAGReplay runs a control. stop_run, cancel and the rulings
// (accept_anyway, retry_at, cancel_task) are idempotent, so they have no
// command ledger: nothing is scanned or written before they act, and a repeat
// is a success with a disposition. Only retry, which starts paid work, keeps
// command-id dedupe, as a keyed lookup of one retained record (findOrBeginReplay).
func (s *Store) controlDAGReplay(ctx context.Context, cmd seam.DAGTaskCommand) (seam.DAGMutation, error) {
	if cmd.Action == seam.DAGActionStopRun || cmd.Action == seam.DAGActionCancel {
		decision, _, err := s.PrepareStop(ctx, cmd)
		if err != nil {
			return seam.DAGMutation{}, err
		}
		return s.RecordStop(ctx, decision)
	}
	rerun := cmd.Action == seam.DAGActionRetryAt && cmd.RetryChoice == "rerun"
	if cmd.Action != seam.DAGActionRetry && !rerun {
		return s.controlDAGCurrent(ctx, cmd)
	}
	request, err := canonicalDAGControlRequest(cmd)
	if err != nil {
		return seam.DAGMutation{}, err
	}
	req := jobfiles.DAGReplayRequest{PrincipalID: string(cmd.Endpoint.PrincipalID), CommandID: string(cmd.CommandID), Operation: string(cmd.Action), RunID: string(cmd.RunID), CanonicalRequest: request}
	begin, err := s.findOrBeginReplay(ctx, req)
	if err != nil {
		return seam.DAGMutation{}, err
	}
	if !begin.Created {
		if begin.Record.Phase == "intent" {
			var queuedTask seam.OpaqueID
			if rerun {
				queuedTask = cmd.TaskID
			}
			return s.reconcileControlReplay(ctx, begin, request, queuedTask)
		}
		return decodeReplayOutcome(begin.Record)
	}
	if validation := validateControlStatic(cmd); validation != nil {
		s.finishControlRefusal(ctx, begin.Job, validation)
		return seam.DAGMutation{}, validation
	}
	marker := &runControlReplayMarker{IntentJobID: begin.Job.ID, IntentGeneration: begin.Record.Generation, PrincipalID: cmd.Endpoint.PrincipalID, CommandID: cmd.CommandID, Request: bytes.Clone(request)}
	out, err := s.controlDAGCurrent(context.WithValue(ctx, controlReplayKey{}, marker), cmd)
	if err != nil {
		var unstarted controlNotStarted
		if errors.As(err, &unstarted) && begin.Job.ID != "" {
			var release jobfiles.DAGReplayCompletion
			jobs, releaseErr := s.jobs()
			if releaseErr == nil {
				if releaseErr = jobs.ReleaseDAGReplayUnstarted(ctx, begin.Job, &release); releaseErr == nil && !release.Committed {
					releaseErr = errors.New("the command record changed hands before it could be released")
				}
			}
			if releaseErr != nil {
				id := replayIdentOfJob(begin.Job, "release_unstarted")
				s.replayLog().Warn("DAG command record not released", "module", "dag", "command_id", id.CommandID, "run_id", id.RunID, "operation", id.Operation,
					"cause", boundedDetail(releaseErr), "effect", "no attempt admitted; release of the command record is unconfirmed")
				return seam.DAGMutation{}, errors.Join(err, releaseErr)
			}
			return seam.DAGMutation{}, err
		}
		var refusal preEffectControlRefusal
		if errors.As(err, &refusal) {
			s.finishControlRefusal(ctx, begin.Job, err)
		}
		return seam.DAGMutation{}, err
	}
	s.finishReplay(ctx, begin.Job, replayMutationOutcome(&out))
	return out, nil
}

// finishControlRefusal saves a typed refusal as the command's result so a
// repeat gets the same answer. A refusal that cannot be saved is only logged.
func (s *Store) finishControlRefusal(ctx context.Context, job jobfiles.Job, original error) {
	if job.ID == "" {
		return
	}
	var typed seam.TypedError
	if !errors.As(original, &typed) {
		s.replayLog().Warn("DAG command refusal not saved", "module", "dag", "command_id", replayIdentOfJob(job, "").CommandID, "cause", boundedDetail(original), "effect", "the refusal is not typed, so a repeat of this command id is answered as already started")
		return
	}
	s.finishReplay(ctx, job, dagReplayOutcome{Refusal: &typed})
}

func (s *Store) reconcileControlReplay(ctx context.Context, begin jobfiles.DAGReplayBegin, request []byte, queuedTask seam.OpaqueID) (seam.DAGMutation, error) {
	jobs, err := s.jobs()
	if err != nil {
		return seam.DAGMutation{}, err
	}
	var job jobfiles.Job
	if queuedTask != "" {
		job, err = jobs.ReadActiveExact(begin.Record.RunID)
	}
	if queuedTask == "" || jobfiles.IsMissing(err) {
		job, _, err = jobs.ReadRetained(begin.Record.RunID)
	}
	if err != nil && !jobfiles.IsMissing(err) {
		refusal := held("command_already_started", "This command ID already started. Retry with the same command ID once the saved run can be read.")
		s.replayLog().Warn("DAG retry run read failed", "module", "dag", "command_id", begin.Record.CommandID, "run_id", begin.Record.RunID,
			"cause", boundedDetail(err), "effect", "no new attempt admitted")
		return seam.DAGMutation{}, errors.Join(refusal, err)
	}
	if err != nil || job.Kind != kindDAG || job.ID != begin.Record.RunID {
		return seam.DAGMutation{}, s.commandAlreadyStarted(begin.Record, "the run has no record that it finished")
	}
	var run runDoc
	if json.Unmarshal(job.Body, &run) != nil {
		return seam.DAGMutation{}, s.commandAlreadyStarted(begin.Record, "the run's record of it cannot be read")
	}
	m := run.ControlReplay[begin.Job.ID]
	if m == nil || string(run.RunID) != begin.Record.RunID || run.Principal != begin.Record.PrincipalID || m.IntentJobID != begin.Job.ID ||
		string(m.PrincipalID) != begin.Record.PrincipalID || string(m.CommandID) != begin.Record.CommandID || !bytes.Equal(m.Request, request) ||
		m.Result.SchemaVersion != seam.DAGMutationSchema || m.Result.CommandID != m.CommandID || m.Result.RunID != run.RunID || m.Result.ReceiptID == "" || m.Result.Revision <= 0 {
		return seam.DAGMutation{}, s.commandAlreadyStarted(begin.Record, "the run holds no matching record that it finished")
	}
	out := m.Result
	if queuedTask != "" {
		if !plainRetryReceiptMatches(out, queuedTask) {
			return seam.DAGMutation{}, s.commandAlreadyStarted(begin.Record, "the run does not confirm this retry intent")
		}
		if out.Disposition == reasonRetryQueued && (m.IntentGeneration != begin.Record.Generation || out.Revision > run.Revision) {
			return seam.DAGMutation{}, s.commandAlreadyStarted(begin.Record, "the run does not confirm this queued retry intent")
		}
	}
	if !restoreMutationActor(&out, m.RecoveryActor) {
		return seam.DAGMutation{}, s.commandAlreadyStarted(begin.Record, "the run's record of who sent it cannot be read")
	}
	s.finishReplay(ctx, begin.Job, replayMutationOutcome(&out))
	return out, nil
}

// commandAlreadyStarted is the one refusal command-id dedupe keeps for a
// repeated retry or create: its first attempt started and the run holds no
// record of how it ended, so a second paid child admission could follow.
func (s *Store) commandAlreadyStarted(record jobfiles.DAGReplayRecord, why string) error {
	s.replayLog().Info("DAG repeated command id not run again", "module", "dag", "command_id", record.CommandID, "run_id", record.RunID, "operation", record.Operation,
		"cause", why, "effect", "refused; the first attempt is not repeated")
	return held("command_already_started", "This command id was already started, but "+why+". It is not run again; send a new command id to try again.")
}
