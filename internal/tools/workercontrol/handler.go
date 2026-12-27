package workercontrol

import (
	"context"
	"errors"
	"log/slog"
	"unicode/utf8"

	"github.com/jeffpierce/gormlin/internal/seam"
	"github.com/jeffpierce/gormlin/internal/tools"
)

// Control is implemented by the common host authority. This tool owns no live
// registry, provider handles, journal transactions, or replacement dispatch.
type Control = seam.LiveWorkerControl

type reply struct {
	Action               string                     `json:"action"`
	CommandID            seam.OpaqueID              `json:"command_id,omitempty"`
	Target               *queryTarget               `json:"target,omitempty"`
	Command              any                        `json:"command,omitempty"`
	Disposition          string                     `json:"disposition,omitempty"`
	Receipts             *[]seam.LiveControlReceipt `json:"receipts,omitempty"`
	Inspection           *queryInspection           `json:"inspection,omitempty"`
	RequestedOperationID seam.OpaqueID              `json:"requested_operation_id,omitempty"`
	Error                *failure                   `json:"error,omitempty"`
}

type commandReply struct {
	CommandID                  seam.OpaqueID          `json:"command_id"`
	ReceiptID                  seam.OpaqueID          `json:"receipt_id"`
	Action                     seam.LiveControlAction `json:"action"`
	OperationID                seam.OpaqueID          `json:"operation_id"`
	State                      string                 `json:"state"`
	Reason                     string                 `json:"reason,omitempty"`
	Disposition                string                 `json:"disposition,omitempty"`
	MovedJobIDs                []seam.OpaqueID        `json:"moved_job_ids,omitempty"`
	Issued                     bool                   `json:"issued"`
	LocalCancellationRequested bool                   `json:"local_cancellation_requested,omitempty"`
	RequestHandedOff           bool                   `json:"request_handed_off,omitempty"`
	Acknowledged               bool                   `json:"acknowledged"`
	TerminalObserved           bool                   `json:"terminal_observed"`
	NoEffect                   bool                   `json:"no_effect"`
	Failure                    *compactFailure        `json:"failure,omitempty"`
	SteerDelivery              *steerDeliverySummary  `json:"steer_delivery,omitempty"`
	WithdrawnHold              *seam.WithdrawnHold    `json:"withdrawn_hold,omitempty"`
	DetachObserved             bool                   `json:"detach_observed,omitempty"`
	DetachObservation          *detachObservation     `json:"detach_observation,omitempty"`
}

type detachObservation struct {
	ReplayIdentityObservation   string   `json:"replay_identity_observation,omitempty"`
	ReplayIdentityUncertainties []string `json:"replay_identity_uncertainties,omitempty"`
	ProgressObservation         string   `json:"progress_observation,omitempty"`
}

type compactFailure struct {
	Source  string `json:"source"`
	Code    string `json:"code"`
	Message string `json:"message"`
}

type steerDeliverySummary struct {
	Mode      string `json:"mode"`
	Boundary  string `json:"boundary,omitempty"`
	HandedOff bool   `json:"handed_off"`
}

type queryFailure struct {
	Code    seam.Code `json:"code"`
	Message string    `json:"message"`
	Source  string    `json:"source,omitempty"`
	Cause   string    `json:"cause,omitempty"`
}

type queryTarget struct {
	OperationID       seam.OpaqueID          `json:"operation_id"`
	ConversationID    seam.OpaqueID          `json:"conversation_id,omitempty"`
	DAGRunID          seam.OpaqueID          `json:"dag_run_id,omitempty"`
	DAGTaskID         seam.OpaqueID          `json:"dag_task_id,omitempty"`
	DAGAttemptID      seam.OpaqueID          `json:"dag_attempt_id,omitempty"`
	State             string                 `json:"state,omitempty"`
	Live              bool                   `json:"live"`
	Reason            string                 `json:"reason,omitempty"`
	ProviderPhase     seam.ProviderLivePhase `json:"provider_phase,omitempty"`
	CanSteer          bool                   `json:"can_steer"`
	CanInterrupt      bool                   `json:"can_interrupt"`
	VendorModelID     string                 `json:"vendor_model_id,omitempty"`
	ForegroundWaiters []queryWaiter          `json:"foreground_waiters,omitempty"`
}

type queryWaiter struct {
	JobID        seam.OpaqueID `json:"job_id"`
	JobAttemptID seam.OpaqueID `json:"job_attempt_id"`
	WaiterID     seam.OpaqueID `json:"waiter_id"`
}

type queryInspection struct {
	RequestedOperationID seam.OpaqueID `json:"requested_operation_id"`
	IdentityKind         string        `json:"identity_kind,omitempty"`
	WorkOriginID         seam.OpaqueID `json:"work_origin_id,omitempty"`
	OriginOperationID    seam.OpaqueID `json:"origin_operation_id,omitempty"`
	AcceptedOperationID  seam.OpaqueID `json:"accepted_operation_id,omitempty"`
	ConversationID       seam.OpaqueID `json:"conversation_id,omitempty"`
	State                string        `json:"state"`
	RetainedActive       bool          `json:"retained_active"`
	ResultAvailable      bool          `json:"result_available"`
	Outcome              seam.Outcome  `json:"outcome,omitempty"`
	Live                 bool          `json:"live"`
	Reason               string        `json:"reason"`
	LiveFailure          *queryFailure `json:"live_failure,omitempty"`
}
type failure struct {
	Code                  seam.Code `json:"code"`
	Message               string    `json:"message"`
	Source                string    `json:"source,omitempty"`
	Cause                 string    `json:"cause,omitempty"`
	ReadOnly              bool      `json:"read_only"`
	PossibleControlEffect bool      `json:"possible_control_effect"`
}

func Handler(control Control) tools.RichHandler {
	return func(ctx context.Context, call tools.ToolCall) (tools.ToolResult, error) {
		if ctx == nil || control == nil {
			return tools.ToolResult{}, errors.New("worker_control authority unavailable")
		}
		if err := ctx.Err(); err != nil {
			return tools.ToolResult{}, err
		}
		p, err := decode(call.Arguments)
		if err != nil {
			return tools.ToolResult{}, err
		}
		actor, err := actorFrom(ctx, call)
		if err != nil {
			return tools.ToolResult{}, err
		}
		out := reply{Action: p.Action}
		switch p.Action {
		case "query":
			out.RequestedOperationID = p.OperationID
			if inspector, ok := control.(seam.WorkerControlInspector); ok {
				var inspection seam.WorkerControlInspection
				inspection, err = inspector.InspectWorkerControl(ctx, actor, p.OperationID)
				if err == nil {
					out.Inspection = projectInspection(inspection)
					if inspection.Target != nil {
						out.Target = projectQueryTarget(inspection, inspection.Target)
					}
				}
				break
			}
			var target seam.LiveControlTarget
			target, err = control.QueryLiveControl(ctx, actor, p.OperationID)
			if err == nil {
				inspection := seam.WorkerControlInspection{AcceptedOperationID: target.OperationID, Live: true}
				out.Inspection = projectInspection(inspection)
				out.Target = projectQueryTarget(inspection, &target)
			}
		case "read":
			out.CommandID = p.CommandID
			var command seam.LiveControlCommand
			command, err = control.ReadLiveControl(ctx, actor, p.CommandID)
			if command.CommandID != "" {
				out.Command = &command
			}
		case "history":
			limit := seam.LiveControlMaxHistory
			if p.Limit != nil {
				limit = *p.Limit
			}
			var receipts []seam.LiveControlReceipt
			receipts, err = control.LiveControlHistory(ctx, actor, seam.LiveControlHistoryQuery{
				OperationID: p.OperationID, UsageAttemptID: p.UsageAttemptID, Limit: limit})
			if err == nil {
				if receipts == nil {
					receipts = []seam.LiveControlReceipt{}
				}
				out.Receipts = &receipts
			}
		default:
			out.CommandID = commandID()
			var command seam.LiveControlCommand
			command, err = control.ControlLive(ctx, seam.LiveControlBegin{CommandID: out.CommandID, Actor: actor,
				Target: seam.LiveControlTarget{OperationID: p.OperationID}, Action: seam.LiveControlAction(p.Action),
				Text: p.Text, JobID: p.JobID, WaiterID: p.WaiterID})
			// A settlement error can follow an issued effect. Retain the returned
			// command alongside the error, so the caller can read rather than retry.
			if command.CommandID != "" {
				out.Command = projectCommand(command)
				if command.Result != nil {
					out.Disposition = command.Result.Disposition
				}
			}
		}
		if err != nil {
			out.Error = serviceFailure(p.Action, err)
		}
		if p.Action == "query" || p.Action == "stop" || p.Action == "steer" || p.Action == "detach" {
			attrs := []any{"module", "tools.workercontrol", "decision_point", "agent_reply_projection", "action", p.Action,
				"operation_id", p.OperationID, "projection", "compact", "detail_path", "worker_read"}
			if out.Command != nil {
				if compact, ok := out.Command.(*commandReply); ok {
					attrs = append(attrs, "command_id", compact.CommandID)
				}
			}
			slog.Info("worker control agent reply projected", attrs...)
		}
		result, encodeErr := tools.JSONResult(out)
		if encodeErr != nil {
			return tools.ToolResult{}, encodeErr
		}
		result.IsError = err != nil
		return result, nil
	}
}

func boundedText(value string, max int) string {
	if len(value) <= max {
		return value
	}
	value = value[:max]
	for !utf8.ValidString(value) {
		value = value[:len(value)-1]
	}
	return value
}

func projectInspection(inspection seam.WorkerControlInspection) *queryInspection {
	out := &queryInspection{RequestedOperationID: inspection.RequestedOperationID, IdentityKind: inspection.IdentityKind,
		WorkOriginID: inspection.WorkOriginID, OriginOperationID: inspection.OriginOperationID,
		AcceptedOperationID: inspection.AcceptedOperationID, ConversationID: inspection.Conversation.ConversationID,
		State: inspection.State, RetainedActive: inspection.RetainedActive, ResultAvailable: inspection.ResultAvailable,
		Outcome: inspection.Outcome, Live: inspection.Live, Reason: inspection.Reason}
	if failure := inspection.LiveFailure; failure != nil {
		out.LiveFailure = &queryFailure{Code: failure.Code, Message: boundedText(failure.Message, 240),
			Source: boundedText(failure.Source, 80), Cause: boundedText(failure.Cause, 80)}
	}
	return out
}
func projectQueryTarget(inspection seam.WorkerControlInspection, target *seam.LiveControlTarget) *queryTarget {
	out := &queryTarget{OperationID: inspection.AcceptedOperationID, ConversationID: inspection.Conversation.ConversationID,
		State: inspection.State, Live: inspection.Live, Reason: inspection.Reason}
	if target == nil {
		return out
	}
	out.OperationID = target.OperationID
	out.ConversationID = target.Conversation.ConversationID
	out.ProviderPhase = target.Provider.Phase
	out.CanSteer, out.CanInterrupt = target.Provider.CanSteer, target.Provider.CanInterrupt
	out.VendorModelID = target.Binding.VendorModelID
	for _, waiter := range target.ForegroundWaiters {
		out.ForegroundWaiters = append(out.ForegroundWaiters, queryWaiter{JobID: waiter.JobID, JobAttemptID: waiter.JobAttemptID, WaiterID: waiter.WaiterID})
	}
	if target.DAG != nil {
		out.DAGRunID, out.DAGTaskID, out.DAGAttemptID = target.DAG.RunID, target.DAG.TaskID, target.DAG.AttemptID
	}
	return out
}

func serviceFailure(action string, err error) *failure {
	code := seam.Code("ERR-WORKER-CONTROL-UNAVAILABLE")
	var value seam.TypedError
	var pointer *seam.TypedError
	var typed *seam.TypedError
	if errors.As(err, &value) && value.Code != "" {
		code = value.Code
		typed = &value
	} else if errors.As(err, &pointer) && pointer != nil && pointer.Code != "" {
		code = pointer.Code
		typed = pointer
	}
	readOnly := action == "query" || action == "read" || action == "history"
	out := &failure{Code: code, ReadOnly: readOnly, PossibleControlEffect: !readOnly,
		Message: "The control did not complete, and it may have taken effect. Use read with the command_id to see what was recorded."}
	if readOnly {
		out.Message = "The retained worker state could not be read. This read-only request issued no control action."
	}
	if typed != nil {
		out.Source, out.Cause = typed.UnderlyingCause.Source, typed.UnderlyingCause.Type
		if typed.Message != "" {
			out.Message = typed.Message
		}
		if typed.UnderlyingCause.Type == seam.CauseTaskOver || typed.UnderlyingCause.Type == seam.CauseSteerNotAllowed {
			out.PossibleControlEffect = false // refused before anything was queued or interrupted
		}
	}
	if code == seam.CodeJobDetachNotApplied {
		// The move was refused before admission: no command record exists and the
		// transfer never started, so the request provably took no effect.
		out.PossibleControlEffect = false
		if typed == nil || typed.Message == "" {
			out.Message = "The move to the background was refused before anything was recorded or moved, so it did not take effect. Retrying with the same command_id is safe."
		}
		slog.Info("worker control refusal classified as not applied", "module", "tools.workercontrol",
			"decision_point", "service_failure_classification", "action", action, "code", code,
			"possible_control_effect", out.PossibleControlEffect, "cause", out.Cause)
	}
	return out
}
