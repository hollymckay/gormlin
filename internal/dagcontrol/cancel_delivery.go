package dagcontrol

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/jeffpierce/gormlin/internal/dag"
	"github.com/jeffpierce/gormlin/internal/seam"
)

// deliverStop asks one attempt's child to stop, and a running operation to cancel. It
// returns the response to record, stopDeliveryPending, or an error.
// The caller already holds the attempt's flight slot; it is released here.
func (s *Service) deliverStop(w dag.CancelWork, via string) (response string, err error) {
	started := time.Now()
	var operation seam.OpaqueID
	var deliveryCause string
	childCommand := stopCommandID(w.AttemptID)
	ctx, cancel := context.WithTimeout(s.ctx, deliverBudget)
	defer cancel()
	defer func() {
		if err == nil && response != stopDeliveryPending && s.cfg.CancelCommands != nil {
			if err = s.cfg.CancelCommands(ctx, w.AttemptID); err != nil {
				response = "" // the repeat stops what is left
			}
		}
		settledResponse := response
		if response == stopDeliveryPending {
			settledResponse = ""
		}
		s.flight.end(w.AttemptID, settledResponse)
		attrs := []any{"module", "dag", "receipt", true, "run_id", w.RunID, "task_id", w.TaskID, "attempt_id", w.AttemptID, "work_origin_id", w.WorkOriginID,
			"command_id", w.CommandID, "child_stop_command_id", childCommand, "operation_id", operation,
			"via", via, "response", response, "elapsed_ms", time.Since(started).Milliseconds(), causeAttr(err)}
		if deliveryCause != "" {
			attrs = append(attrs, "cause", deliveryCause)
		}
		key := "cancel:" + string(w.AttemptID)
		if err != nil {
			s.cancelRecoverFailing.Fail(s.cfg.Logger, slog.LevelWarn, key, errCause(err), "DAG stop not delivered to attempt",
				append(attrs, "effect", "repeated in the background at backoff until it is recorded")...)
			if s.ctx.Err() == nil {
				s.book.armCancelRetry()
			}
			return
		}
		if response == stopDeliveryPending {
			s.cfg.Logger.Info("DAG stop delivery pending", append(attrs, "effect", "the child admission owns delivery; the response stays pending and is checked again")...)
			if s.ctx.Err() == nil {
				s.book.armCancelRetry()
			}
			return
		}
		s.cfg.Logger.Info("DAG stop delivered to attempt", append(attrs, "effect", "the child was asked to stop")...)
		s.cancelRecoverFailing.Recover(s.cfg.Logger, key, "DAG stop delivered to attempt after earlier failures")
	}()
	producer, err := s.cfg.Store.OpenStopTargetProducer(ctx, s.ctx, w)
	if err != nil {
		return "", err
	}
	stopChildWork := s.cfg.Conversations.StopChildWork
	if s.flight.stopChildWork != nil {
		stopChildWork = s.flight.stopChildWork
	}
	reply, err := stopChildWork(ctx, producer, seam.ChildStopCommand{CommandID: childCommand, ChildWorkOriginID: w.WorkOriginID, ProducerRevision: 1})
	if err != nil {
		return "", err
	}
	switch reply.Disposition {
	case stopDeliveryPending:
		return stopDeliveryPending, nil
	case "stopped":
		if reply.Stop == nil {
			return "", errors.New("the child stop returned no receipt")
		}
		x := reply.Stop
		operation = x.OperationID
		_, err = s.cfg.Conversations.CaptureChildResult(ctx, producer, seam.ChildResultCaptureCommand{CommandID: captureCommandID(w.AttemptID), ChildWorkOriginID: w.WorkOriginID, ProducerRevision: 1,
			Source: seam.ChildResultSource{Kind: "unadmitted_stop", OperationID: x.OperationID, ReceiptID: x.ReceiptID}})
		if err != nil {
			return "", err
		}
		return "stopped_before_admission", nil
	case "already_finished":
		if reply.Invocation == nil || reply.Invocation.Accepted.OperationID == "" || reply.Invocation.Result == nil {
			return "", errors.New("the child stop returned no qualified terminal invocation")
		}
		if reply.Invocation.WorkOriginID != w.WorkOriginID {
			deliveryCause = "foreign_work_origin"
			return "", errors.New("the child stop returned a foreign work origin")
		}
		if reply.Invocation.Result.OperationID != reply.Invocation.Accepted.OperationID {
			deliveryCause = "host_reply_records_disagreed"
		}
		operation = reply.Invocation.Accepted.OperationID
		return string(seam.CompletedBeforeCancel), nil
	case "cancel_requested":
		if reply.Invocation == nil || reply.WorkStop == nil || reply.WorkStop.LatestOperationID == "" || reply.Invocation.Accepted.OperationID == "" {
			return "", errors.New("the child stop returned no matching latest operation to cancel")
		}
		if reply.Invocation.WorkOriginID != w.WorkOriginID || reply.WorkStop.WorkOriginID != w.WorkOriginID {
			deliveryCause = "foreign_work_origin"
			return "", errors.New("the child stop returned a foreign work origin")
		}
		if reply.WorkStop.LatestOperationID != reply.Invocation.Accepted.OperationID || reply.WorkStop.InvocationSequence != reply.Invocation.Sequence {
			deliveryCause = "host_reply_records_disagreed"
		}
		operation = reply.Invocation.Accepted.OperationID
		// The child's turn records the DAG run that stopped it, never "the operator" (gormlin_bugs:349).
		outcome, cancelErr := s.cfg.Messages.Cancel(seam.WithCancelActor(ctx, "dag_run:"+string(w.RunID), "dag.stop_delivery."+via), operation)
		if cancelErr != nil {
			return "", cancelErr
		}
		if outcome == seam.CancelNotFound {
			if result := reply.Invocation.Result; result != nil && result.OperationID == operation {
				return string(seam.CompletedBeforeCancel), nil
			}
			deliveryCause = "child_operation_not_found"
			return "", errors.New("the message authority did not find the exact child operation")
		}
		return string(outcome), nil
	}
	return "", fmt.Errorf("the child stop returned an unknown disposition %q", reply.Disposition)
}
