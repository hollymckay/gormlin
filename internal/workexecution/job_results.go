package workexecution

import (
	"context"
	"errors"
	"log/slog"

	"github.com/jeffpierce/gormlin/internal/jobs"
	"github.com/jeffpierce/gormlin/internal/seam"
)

const jobResultsPerPass = 4

// queuedResults reads the job results already queued in process; a finished job queues its own result when
// its file is written, so delivering it reads no other job file. An outbox without that read falls back to
// the scanning one.
func (e *Executor) queuedResults(ctx context.Context, limit int) ([]seam.JobResultOutboxRecord, bool, error) {
	if queued, ok := e.jobResults.(interface {
		QueuedJobResultsForDelivery(context.Context, int) ([]seam.JobResultOutboxRecord, bool, error)
	}); ok {
		return queued.QueuedJobResultsForDelivery(ctx, limit)
	}
	if queued, ok := e.jobResults.(interface {
		QueuedJobResults(context.Context, int) ([]seam.JobResultOutboxRecord, error)
	}); ok {
		rows, err := queued.QueuedJobResults(ctx, limit)
		return rows, false, err
	}
	rows, err := e.jobResults.PendingJobResults(ctx, limit)
	return rows, false, err
}

// deliverJobResults counts saved deliveries toward the pass budget so refused writes cannot block later rows.
// The retained enrolled state means publication, never provider completion.
func (e *Executor) deliverJobResults(ctx context.Context, revision uint64) (held bool) {
	if e.jobResults == nil {
		return false
	}
	deliver := func(row seam.JobResultOutboxRecord) bool {
		if row.State == seam.JobResultHeld && jobs.JobResultHoldIsFinal(row.ReasonCode) {
			return false // lifecycle checks may settle it later; never repeat an uncertain wake
		}
		var pub seam.JobResultPublication
		var deliveryErr error
		if row.Publication != nil {
			// The wake was already published and its receipt saved; it is not sent
			// again. The saved receipt is what the delivery records.
			pub = *row.Publication
			e.log.Info("job result already published; the saved receipt is kept", "module", "workexecution", "result_id", row.ResultID,
				"job_id", row.Result.Source.JobID, "wake_origin_id", pub.Wake.WorkOriginID, "receipt_id", pub.ReceiptID, "queued_state", row.State,
				"effect", "no second wake is published; the delivery is recorded as enrolled with the saved receipt")
		} else {
			pub, deliveryErr = e.jobPublisher.PublishJobResult(ctx, row.ResultID, revision)
		}
		delivery := seam.JobResultDelivery{State: seam.JobResultEnrolled, Publication: &pub}
		if deliveryErr != nil {
			delivery.State, delivery.ReasonCode, delivery.Publication = seam.JobResultHeld, jobDeliveryReason("publication", deliveryErr), row.Publication
			// A parent that no longer exists is waited for (it may come back from the archive), not retried;
			// neither is a wake whose outcome is unknown (claimed or withdrawn): trying again returns the same
			// refusal, so it is held for review rather than retried every backoff.
			held = held || !(conversationMissing(deliveryErr) || jobs.JobResultHoldIsFinal(delivery.ReasonCode))
		}
		var recordErr error
		var retention *seam.JobResultRetentionError
		if errors.As(deliveryErr, &retention) {
			recordErr = retention.Err
		} else if deliveryErr != nil || row.Publication != nil {
			// A new wake has already enrolled before activation. Legacy receipts
			// and holds have no queue write to finish the handoff.
			_, recordErr = e.jobResults.RecordJobResultDelivery(ctx, row.ResultID, row.Revision, delivery)
		}
		parentStatus := seam.JobResultParentStatus{State: seam.JobResultParentUnreadable, Cause: "parent_status_reader_unavailable"}
		parentRecheckAvailable := false
		if recordErr == nil && deliveryErr != nil && jobs.JobResultHoldIsFinal(delivery.ReasonCode) {
			if evaluator, ok := e.jobResults.(interface {
				EvaluateHeldJobResult(context.Context, seam.OpaqueID) (seam.JobResultOutboxRecord, seam.JobResultParentStatus, error)
			}); ok {
				parentRecheckAvailable = true
				evaluated, status, evalErr := evaluator.EvaluateHeldJobResult(ctx, row.ResultID)
				if evalErr != nil {
					e.log.DebugContext(ctx, "job result hold parent status could not be evaluated", "module", "workexecution",
						"result_id", row.ResultID, "job_id", row.Result.Source.JobID, "cause", boundedError(evalErr))
				} else {
					parentStatus = status
					if evaluated.State == seam.JobResultDismissed {
						delivery.State, delivery.ReasonCode = evaluated.State, evaluated.ReasonCode
					}
				}
			}
		}
		if recordErr != nil {
			cause := boundedError(recordErr)
			e.notes.Fail(e.log, slog.LevelError, "retain:"+string(row.ResultID), cause, "job result delivery retention incomplete",
				"receipt", true, "result_id", row.ResultID, "job_id", row.Result.Source.JobID, "effect", "delivery state not saved; retried at backoff", "cause", cause)
			return false
		}
		e.notes.Recover(e.log, "retain:"+string(row.ResultID), "job result delivery retention recovered", "result_id", row.ResultID)
		if row.State != delivery.State || row.ReasonCode != delivery.ReasonCode {
			fields := []any{"receipt", true, "delivery_kind", "conversation_inbox", "result_id", row.ResultID,
				"job_id", row.Result.Source.JobID, "job_attempt_id", row.Result.Source.JobAttemptID,
				"parent_operation_id", row.Result.Parent.OperationID, "state", delivery.State,
				"reason", delivery.ReasonCode, "source_config_revision", row.Result.Parent.ConfigRevision,
				"requested_wake_config_revision", revision}
			if delivery.Publication != nil {
				fields = append(fields, "wake_origin_id", delivery.Publication.Wake.WorkOriginID,
					"wake_config_revision", delivery.Publication.Wake.ConfigRevision)
			}
			if deliveryErr != nil {
				fields = append(fields, "cause", boundedError(deliveryErr))
			}
			e.log.Info("job result delivery observed", fields...)
			if deliveryErr != nil && jobs.JobResultHoldIsFinal(delivery.ReasonCode) {
				switch parentStatus.State {
				case seam.JobResultParentActive:
					// No retry: an active parent changes by an event, not by time. The Jobs held list,
					// boot and the next recovery pass settle it once its parent has ended.
					e.log.Warn("job result delivery held for review", "module", string(seam.ModuleConversation), "result_id", row.ResultID,
						"job_id", row.Result.Source.JobID, "parent_conversation_id", row.Result.Parent.Conversation.ConversationID,
						"parent_operation_id", row.Result.Parent.OperationID, "parent_work_origin_id", row.Result.Parent.ParentWorkOriginID,
						"reason", delivery.ReasonCode, "cause", boundedError(deliveryErr),
						"operator_action", "Deliver it to the chat or dismiss it in Jobs",
						"effect", "the parent was not woken with this result and it is not retried; manual delivery may duplicate a wake")
				case seam.JobResultParentUnreadable:
					// Still held and still the operator's to resolve: keep the WARN
					// (jeff:167, held_review B3) and name why the parent could not be read.
					held = held || parentRecheckAvailable // retry only the parent-status read, not the held delivery
					e.log.Warn("job result delivery held for review", "module", string(seam.ModuleConversation), "result_id", row.ResultID,
						"job_id", row.Result.Source.JobID, "parent_conversation_id", row.Result.Parent.Conversation.ConversationID,
						"parent_operation_id", row.Result.Parent.OperationID, "parent_work_origin_id", row.Result.Parent.ParentWorkOriginID,
						"reason", delivery.ReasonCode, "cause", boundedError(deliveryErr),
						"parent_status", string(parentStatus.State), "parent_status_cause", parentStatus.Cause,
						"operator_action", "Deliver it to the chat or dismiss it in Jobs",
						"effect", "the parent was not woken with this result and it is not retried; manual delivery may duplicate a wake")
				}
			}
		}
		return true
	}

	const maxRead = 100 // jobs.Store.queuedJobResults rejects larger reads.
	deferred := make(map[seam.OpaqueID]bool)
	saved := 0
pages:
	for {
		limit := min(maxRead, jobResultsPerPass+len(deferred))
		probe := saved == jobResultsPerPass
		if probe {
			// Probe past every refusal because a full page alone does not prove more work exists.
			limit = min(maxRead, len(deferred)+1)
		}
		rows, retryRows, err := e.queuedResults(ctx, limit)
		if err != nil {
			err = at("list_job_results", err)
			e.notes.Fail(e.log, slog.LevelWarn, "job_results", boundedError(err), "job result reconciliation held", "effect", "job results not delivered this pass; retried at backoff", "cause", boundedError(err))
			held = true
			break
		}
		e.notes.Recover(e.log, "job_results", "job result reconciliation recovered")
		held = held || retryRows
		for _, row := range rows {
			if deferred[row.ResultID] {
				continue
			}
			if ctx.Err() != nil {
				break pages
			}
			if saved == jobResultsPerPass {
				if limit < maxRead {
					e.owe(owed{jobs: true}, "more_job_results", false)
				}
				break pages
			}
			if deliver(row) {
				saved++
			} else {
				deferred[row.ResultID] = true
				held = true
			}
		}
		if len(rows) < limit || limit == maxRead || probe {
			break
		}
	}
	if held {
		e.retry.arm(owed{recovery: true})
	}
	return held
}

// recoverJobResults re-examines every retained job result once: the catch-up for results owed across a
// restart, the delivery after an unarchive, and the retry of results that were held or whose parent could not
// be read. It then delivers what it queued. The retry stays armed, at a growing backoff, only while a read
// failed or a delivery is held; final holds and archived parents arm nothing, so an idle executor has no timer.
func (e *Executor) recoverJobResults(ctx context.Context, revision uint64) {
	if e.jobResults == nil {
		return
	}
	recoverer, ok := e.jobResults.(interface {
		RecoverJobResults(context.Context) (int, int, error)
	})
	if !ok {
		if !e.deliverJobResults(ctx, revision) {
			e.retry.disarm(owed{recovery: true})
		}
		return
	}
	queued, unreadable, err := recoverer.RecoverJobResults(ctx)
	if err != nil {
		if ctx.Err() == nil {
			err = at("recover_job_results", err)
			e.notes.Fail(e.log, slog.LevelWarn, "job_recovery", boundedError(err), "job result recovery held", "effect", "owed job results wait; retried at backoff", "cause", boundedError(err))
			e.retry.arm(owed{recovery: true})
		}
		return
	}
	e.notes.Recover(e.log, "job_recovery", "job result recovery recovered")
	held := e.deliverJobResults(ctx, revision)
	if unreadable > 0 || held {
		delay := e.retry.arm(owed{recovery: true})
		e.log.Debug("job result recovery retry armed", "retry_in", delay, "unreadable_reads", unreadable, "held", held, "queued", queued)
		return
	}
	// Delivered and nothing armed: idle. INFO once per transition, from boot or from an armed retry (its delay
	// is kept until this disarm, whichever step armed it); a repeat (an unarchive) is DEBUG. The store's DEBUG
	// "job result recovery owes no read retry" carries the counts.
	e.retry.mu.Lock()
	wasArmed := e.retry.recovery.delay > 0
	e.retry.mu.Unlock()
	e.retry.disarm(owed{recovery: true})
	if wasArmed {
		e.notes.Clear("job_recovery_idle")
	}
	e.notes.Fail(e.log, slog.LevelInfo, "job_recovery_idle", "", "job result recovery idle", "module", "workexecution", "queued", queued,
		"effect", "no recovery retry is armed: final holds wait for the operator in Jobs; archived-parent results are delivered when their chat comes back")
}

func jobDeliveryReason(stage string, err error) string {
	reason := "job_result_" + stage + "_held"
	var typed seam.TypedError
	if errors.As(err, &typed) {
		switch typed.UnderlyingCause.Type {
		case "job_result_delivery_unknown", "job_result_source_evidence_unavailable", "job_result_withdrawn":
			return typed.UnderlyingCause.Type
		}
		if typed.Code != "" {
			reason += ":" + string(typed.Code)
		}
	}
	return trim(reason, 128)
}
