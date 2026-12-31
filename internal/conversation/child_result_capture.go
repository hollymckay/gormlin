package conversation

import (
	"context"
	"errors"
	"fmt"
	"math"
	"time"

	"github.com/jeffpierce/gormlin/internal/seam"
)

func validateChildResultCaptureCommand(cmd seam.ChildResultCaptureCommand) error {
	for _, id := range []seam.OpaqueID{cmd.CommandID, cmd.ChildWorkOriginID, cmd.Source.OperationID, cmd.Source.ReceiptID, cmd.Source.DecisionCommandID, cmd.Source.RecoveryEventID} {
		if id != "" && !boundedIdentity(string(id), 512) {
			return admissionProtocol("capture_identity", "The child result capture identity is invalid.")
		}
	}
	if cmd.CommandID == "" || cmd.ChildWorkOriginID == "" || cmd.ProducerRevision <= 0 || cmd.Source.Kind == "" || cmd.Source.OperationID == "" || cmd.Source.ReceiptID == "" {
		return admissionProtocol("capture_shape", "The child result capture command is incomplete.")
	}
	switch cmd.Source.Kind {
	case "admission_decision":
		if cmd.Source.DecisionCommandID == "" || cmd.Source.RecoveryEventID != "" {
			return admissionProtocol("capture_source", "The admission decision source coordinates are invalid.")
		}
	case "provider_result", "conversation_result", "unadmitted_stop", "operator_work_stop", "native_local_abandon", "ordinary_local_abandon", childSourceRestart:
		if cmd.Source.DecisionCommandID != "" || cmd.Source.RecoveryEventID != "" {
			return admissionProtocol("capture_source", "The provider result source coordinates are invalid.")
		}
	case "recovered_completion", "recovery_retirement":
		if cmd.Source.RecoveryEventID == "" || cmd.Source.DecisionCommandID != "" {
			return admissionProtocol("capture_source", "The recovery source coordinates are invalid.")
		}
	default:
		return admissionProtocol("capture_source", "The child result source kind is invalid.")
	}
	return nil
}

// checkChildResultCommandCollision accepts every command id: command ids are not remembered, so
// there is nothing to collide with.
func checkChildResultCommandCollision(_ context.Context, _ seam.OpaqueID) error {
	return nil
}

func (s *Store) CaptureChildResult(ctx context.Context, producer *WorkProducer, command seam.ChildResultCaptureCommand) (seam.ChildResultObservation, error) {
	ctx, flushNotifications := stateNotificationScope(ctx)
	defer flushNotifications()
	var root string
	// Invalid requests have no owner effects and retain their existing errors.
	if s != nil && producer != nil && producer.validFor(s) == nil && validateChildResultCaptureCommand(command) == nil {
		var err error
		root, err = s.childCapturePendingRoot()
		if err != nil {
			return seam.ChildResultObservation{}, err
		}
		finish, err := s.beginChildCaptureOperation(ctx, producer, command)
		if err != nil {
			return seam.ChildResultObservation{}, err
		}
		defer finishAfterStateNotifications(ctx, finish)
	}
	out, err := s.captureChildResult(ctx, root, producer, command)
	if err == nil || s == nil {
		if err == nil && s != nil {
			notifyStateContext(ctx, seam.StateTopicJobs, seam.StateScopeGlobal, 0)
		}
		return out, err
	}
	if isPermanentChildCaptureRefusal(err) {
		refusal, settledNow, settleErr := s.settleChildResultCaptureRefusal(ctx, producer, command, err)
		if settleErr == nil {
			if settledNow && s.log != nil {
				s.log.Info("conversation.child.result_capture_refused", "module", "conversation", "receipt", true, "effect", "the child's result is settled as refused and no parent wake is published", "command_id", safeLogID(command.CommandID),
					"child_origin_id", safeLogID(command.ChildWorkOriginID), "operation_id", safeLogID(command.Source.OperationID),
					"source_kind", command.Source.Kind, "source_receipt_id", safeLogID(command.Source.ReceiptID), "code", admissionErrorCode(err),
					"cause_type", refusal.CauseType, "cause", refusal.Cause)
			}
			return out, seam.ChildResultCaptureSettledError{RefusalID: refusal.RefusalID, Cause: err}
		}
		err = errors.Join(err, settleErr)
	}
	if s.log != nil {
		code, causeType, cause := childCaptureRefusalCause(err)
		refusalLog(s.log, err, "conversation.child.result_capture_refused", "module", "conversation", "command_id", safeLogID(command.CommandID),
			"child_origin_id", safeLogID(command.ChildWorkOriginID), "operation_id", safeLogID(command.Source.OperationID),
			"source_kind", command.Source.Kind, "source_receipt_id", safeLogID(command.Source.ReceiptID), "code", code, "cause_type", causeType, "cause", cause)
	}
	return out, err
}

func (s *Store) captureChildResult(ctx context.Context, root string, producer *WorkProducer, command seam.ChildResultCaptureCommand) (seam.ChildResultObservation, error) {
	var empty seam.ChildResultObservation
	if producer == nil {
		return empty, producerUnavailable("producer_capability_invalid")
	}
	if err := producer.validFor(s); err != nil {
		return empty, err
	}
	if err := validateChildResultCaptureCommand(command); err != nil {
		return empty, err
	}
	st, err := s.children()
	if err != nil {
		return empty, err
	}
	existing, found, err := s.replayCapturedChildResult(ctx, st, command)
	if err != nil {
		return existing, err
	}
	if found {
		s.log.Info("conversation.child.result_capture_deduplicated", "module", "conversation", "command_id", command.CommandID, "result_id", existing.ResultID, "source_receipt_id", existing.Source.ReceiptID)
		return existing, nil
	}
	if err = producer.validator(ctx, producer.identity, command.ProducerRevision); err != nil {
		return empty, typedAdmissionError(err, seam.CodeRouteUnavailable, seam.PhaseRouting, "producer_resource_refused", "The child result producer is unavailable.")
	}
	obs, err := resolveChildOutcome(ctx, producer, command.ChildWorkOriginID, command.Source)
	if err != nil {
		return empty, err
	}
	turnFacts := taskTurnFacts(obs.Response)
	// The whole run is in the child's transcript; the result keeps the final answer and a reference.
	obs = s.slimCapturedResult(ctx, obs)
	if err = producer.validFor(s); err != nil {
		return empty, err
	}
	hold, err := beginPendingCaptureHold(s.homes.Jobs, command.ChildWorkOriginID)
	if err != nil {
		return empty, err
	}
	defer hold.closeIfDetached()
	locked := false
	defer func() {
		if locked {
			childCloseoutMu.Unlock()
		}
	}()
	// Captures write their job file under childCloseoutMu, so a capture of the
	// same origin that is still writing finishes before this one goes on, unless
	// this capture's context ends first.
	if err = s.lockChildCloseout(ctx, "capture_write", "child_origin_id", safeLogID(command.ChildWorkOriginID), "command_id", safeLogID(command.CommandID)); err != nil {
		return empty, err
	}
	locked = true
	obs.CloseoutRolloverCommandID, err = closeoutRolloverFor(ctx, obs)
	if err != nil {
		return empty, err
	}
	if obs, err = s.judgeTaskTurn(ctx, st, obs, turnFacts); err != nil {
		return empty, err
	}
	st.mu.Lock()
	if saved, ok := st.resultForSourceLocked(command.ChildWorkOriginID, command.Source); ok {
		// Keep the identity under the lock; open its file only after releasing it.
		raced := childResultSnapshot{obs: saved}
		st.mu.Unlock()
		childCloseoutMu.Unlock()
		locked = false
		current, found, replayErr := s.replayCapturedChildResult(ctx, st, command)
		if !found && replayErr == nil {
			// A concurrent write finished first; the replay no longer sees it, so
			// answer from the observation captured under the lock and let its own
			// error stand if the run can no longer be read.
			return raced.full(s)
		}
		return current, replayErr
	}
	if st.resultSeq == math.MaxInt64 {
		st.mu.Unlock()
		return empty, journalError(seam.CodeRouteUnavailable, "child_result_sequence_exhausted", "Child result ordering is exhausted; retain the source and inspect the saved results.")
	}
	for st.resultSeq >= st.resultSeqLimit {
		high := st.resultSeq
		st.mu.Unlock()
		first, last, err := s.reserveChildSequence(high, false)
		if err != nil {
			return empty, fmt.Errorf("reserve child result order: %w", err)
		}
		st.mu.Lock()
		st.resultSeq = max(st.resultSeq, first-1)
		st.resultSeqLimit = last
	}
	st.resultSeq++
	obs.SchemaVersion = seam.ChildResultSchema
	obs.ResultID = seam.NewOpaqueID()
	obs.ReceiptID = seam.NewOpaqueID()
	obs.ResultSequence = st.resultSeq
	obs.Producer = producer.identity
	obs.CreatedAt = time.Now().UTC()
	st.mu.Unlock()
	pointers := childPointers{}
	pointers.result(obs)
	if err := pointers.save(s.homes.Files); err != nil {
		return empty, err
	}
	stateKnown, lease, err := s.captureResultInJob(ctx, root, producer.identity, command, obs, hold)
	if err != nil {
		childCloseoutMu.Unlock()
		locked = false
		s.log.Error("conversation.child.result_record_failed", "module", "conversation", "result_id", obs.ResultID, "child_origin_id", obs.ChildWorkOriginID, "cause", err.Error(),
			"effect", "the result is not saved, so it is not published; the capture returns this error and can be retried")
		return empty, err
	}
	defer lease.release()
	st.mu.Lock()
	st.results[obs.ResultID] = resultHeader(obs)
	// Fence the restart outcome before releasing the lease or signaling
	// delivery. A stop receipt for a historical assignment is also local.
	_, boot := st.bootOrigins[obs.ChildWorkOriginID]
	if _, live := st.origins[obs.ChildWorkOriginID]; !live || boot || obs.Source.Kind == childSourceRestart {
		st.earlier[obs.ResultID] = struct{}{}
	}
	st.mu.Unlock()
	signalWork(WorkChangeCapture)
	if obs.Producer.Kind == seam.DAGRunWorkProducerKind {
		// Input that waited for this capture goes to the next turn of an open
		// task, or to an ordinary turn when the task is over (TaskTurnOwnsInbox).
		signalWork(WorkChangeInbox)
	}
	lease.finishDetached()
	childCloseoutMu.Unlock()
	locked = false
	s.log.Info("conversation.child.result_captured", "module", "conversation", "job_state_kept", !stateKnown, "command_id", command.CommandID, "result_id", obs.ResultID, "receipt_id", obs.ReceiptID, "result_sequence", obs.ResultSequence, "child_origin_id", obs.ChildWorkOriginID, "source_kind", obs.Source.Kind, "source_operation_id", obs.Source.OperationID, "source_receipt_id", obs.Source.ReceiptID, "outcome", obs.Outcome, "task_open", obs.TaskTurn != nil && obs.TaskTurn.Open)
	return obs, nil
}

// resultForSource captures the identity to read after releasing st.mu.
func (st *childState) resultForSource(origin seam.OpaqueID, source seam.ChildResultSource) (childResultSnapshot, bool) {
	st.mu.Lock()
	defer st.mu.Unlock()
	saved, ok := st.resultForSourceLocked(origin, source)
	if !ok {
		return childResultSnapshot{}, false
	}
	return childResultSnapshot{obs: saved}, true
}

func (st *childState) resultForSourceLocked(origin seam.OpaqueID, source seam.ChildResultSource) (seam.ChildResultObservation, bool) {
	for _, r := range st.results {
		if r.ChildWorkOriginID == origin && r.Source.Kind == source.Kind && r.Source.ReceiptID == source.ReceiptID {
			return r, true
		}
	}
	return seam.ChildResultObservation{}, false
}
