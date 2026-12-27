package bridge

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jeffpierce/gormlin/internal/seam"
)

const (
	SchemaLiveControlQuery   = seam.SchemaLiveControlQuery
	SchemaLiveControlCommand = seam.SchemaLiveControlCommand
	SchemaLiveControlRead    = seam.SchemaLiveControlRead
	SchemaLiveControlHistory = seam.SchemaLiveControlHistory
)

func init() {
	for _, schema := range []string{SchemaLiveControlQuery, SchemaLiveControlRead, SchemaLiveControlHistory} {
		schemaTable[KindQuery][schema] = struct{}{}
	}
	schemaTable[KindCommand][SchemaLiveControlCommand] = struct{}{}
	for _, schema := range []string{SchemaLiveControlQuery, SchemaLiveControlCommand, SchemaLiveControlRead, SchemaLiveControlHistory} {
		schemaTable[KindReply][schema] = struct{}{}
	}
}

// The wire shapes live in seam so the page's TypeScript is generated from them.
type (
	liveControlPayload    = seam.LiveControlRequest
	liveControlReply      = seam.LiveControlReply
	liveControlReplyError = seam.LiveControlReplyError
)

func (r *Router) routeLiveControl(env Envelope, deps Deps, log *slog.Logger) {
	if deps.LiveControls == nil || deps.Endpoint == nil || deps.Lanes == nil {
		r.replyError(env, seam.CodeRouteUnavailable, "Worker controls are unavailable.", log)
		return
	}
	request, err := decodeLiveControl(env)
	if err != nil {
		r.replyError(env, seam.CodeProtocolUnqualified, err.Error(), log)
		return
	}
	// Copy the current host endpoint before asynchronous admission. No decoded
	// actor, principal, or endpoint can replace this authority witness.
	endpoint := *deps.Endpoint
	actor := seam.LiveControlActor{PrincipalID: endpoint.PrincipalID, Endpoint: &endpoint}
	lane := seam.LaneDiagnostic
	if env.SchemaVersion == SchemaLiveControlCommand {
		lane = seam.LaneCommand
		if request.Action == seam.LiveControlStop {
			lane = seam.LaneCancel
		}
	}
	arrived := time.Now()
	ok, rejection := deps.Lanes.SubmitRecoveryRequest(lane, env, func(ctx context.Context) {
		ctx, cancel := context.WithCancel(ctx)
		defer cancel()
		if env.SchemaVersion == SchemaLiveControlCommand {
			log.Info("worker control request started", "receipt", true, "correlation_id", env.CorrelationID,
				"control_command_id", request.CommandID, "action", request.Action, "operation_id", request.OperationID,
				"job_id", request.JobID, "waiter_id", request.WaiterID, "queue_ms", time.Since(arrived).Milliseconds())
		}
		reply, callErr := executeLiveControl(ctx, deps.LiveControls, actor, env.SchemaVersion, request)
		if callErr != nil {
			// The cause goes in the log and in the reply, in plain words; whether
			// the control took effect is on the command when one came back.
			cause := callErr.Error()
			reply.Error = &liveControlReplyError{Code: typedCode(callErr, seam.CodeRouteUnavailable), Message: cause}
			message := "worker control request unsettled"
			if reply.Error.Code == seam.CodeJobDetachNotApplied {
				message = "worker control request not applied"
			}
			log.Warn(message, "receipt", true, "schema", env.SchemaVersion,
				"correlation_id", env.CorrelationID, "control_command_id", reply.CommandID, "code", reply.Error.Code,
				"cause", cause, "elapsed_ms", time.Since(arrived).Milliseconds())
		} else if env.SchemaVersion == SchemaLiveControlCommand {
			log.Info("worker control request answered", "receipt", true, "correlation_id", env.CorrelationID,
				"control_command_id", reply.CommandID, "action", request.Action, "operation_id", request.OperationID,
				"elapsed_ms", time.Since(arrived).Milliseconds())
		}
		raw, encodeErr := json.Marshal(reply)
		if encodeErr != nil || len(raw) > 16<<20 {
			trimLiveControlReply(&reply)
			reply.Truncated = true
			dropped := 0
			reply.DroppedCount = &dropped
			raw, encodeErr = json.Marshal(reply)
			if encodeErr == nil && len(raw) > 16<<20 && reply.Receipts != nil {
				raw, encodeErr = boundLiveControlReceipts(&reply, (16<<20)-1024)
			}
			if encodeErr != nil || len(raw) > 16<<20 {
				reply = liveControlReply{CommandID: reply.CommandID, Error: &liveControlReplyError{
					Code: seam.CodeProtocolUnqualified, Message: "The retained control reply exceeds its read limit or could not be encoded. Read the command by command_id or request a smaller history; delivery failure does not establish no effect."}}
				raw, encodeErr = json.Marshal(reply)
			}
			log.Warn("worker control reply bounded", "receipt", true, "schema", env.SchemaVersion,
				"correlation_id", env.CorrelationID, "control_command_id", reply.CommandID, "cause", "reply_too_large", "truncated", true)
		}
		kind, payload := OutboundWire(KindReply, env.SchemaVersion, env.CorrelationID, reply)
		r.post(kind, payload, env.CorrelationID)
	})
	if !ok {
		r.replyRejection(env, rejection, log)
	}
}

func boundLiveControlReceipts(reply *liveControlReply, maxBytes int) ([]byte, error) {
	all := *reply.Receipts
	low, high := 0, len(all)
	for low < high {
		keep := low + (high-low+1)/2
		dropped := len(all) - keep
		reply.Receipts = receiptPrefix(all, keep)
		reply.DroppedCount = &dropped
		raw, err := json.Marshal(reply)
		if err == nil && len(raw) <= maxBytes {
			low = keep
		} else {
			high = keep - 1
		}
	}
	dropped := len(all) - low
	reply.Receipts = receiptPrefix(all, low)
	reply.DroppedCount = &dropped
	return json.Marshal(reply)
}

func receiptPrefix(receipts []seam.LiveControlReceipt, count int) *[]seam.LiveControlReceipt {
	kept := receipts[:count]
	return &kept
}

func trimLiveControlReply(reply *liveControlReply) {
	if reply.Command != nil {
		command := reply.Command
		command.Text, command.Waiter = "", nil
		command.Actor, command.OriginalActor, command.Target = seam.LiveControlActor{}, seam.LiveControlActor{}, seam.LiveControlTarget{}
		if command.Result != nil {
			// The result pointer can be shared with the retained command record
			// (a steer read back from the authority's own map): trim a copy.
			trimmed := *command.Result
			result := &trimmed
			command.Result = result
			result.SteerDelivery, result.Detach = nil, nil
			result.Failure, result.PriorFailure = nil, nil
			result.ReturnedTurnID, result.TerminalStatus, result.Reason = "", "", ""
			result.Target = seam.LiveControlTarget{}
		}
	}
	if reply.Receipts != nil {
		for i := range *reply.Receipts {
			receipt := &(*reply.Receipts)[i]
			receipt.Text, receipt.Waiter, receipt.Target = "", nil, seam.LiveControlTarget{}
			receipt.Result.SteerDelivery, receipt.Result.Detach = nil, nil
			receipt.Result.Failure, receipt.Result.PriorFailure = nil, nil
			receipt.Result.ReturnedTurnID, receipt.Result.TerminalStatus, receipt.Result.Reason = "", "", ""
			receipt.Result.Target = seam.LiveControlTarget{}
		}
	}
}

func executeLiveControl(ctx context.Context, control seam.LiveWorkerControl, actor seam.LiveControlActor, schema string, p liveControlPayload) (liveControlReply, error) {
	var reply liveControlReply
	var err error
	switch schema {
	case SchemaLiveControlQuery:
		var target seam.LiveControlTarget
		target, err = control.QueryLiveControl(ctx, actor, p.OperationID)
		if err == nil {
			reply.Target = &target
		}
	case SchemaLiveControlCommand, SchemaLiveControlRead:
		reply.CommandID = p.CommandID
		var command seam.LiveControlCommand
		if schema == SchemaLiveControlCommand {
			command, err = control.ControlLive(ctx, seam.LiveControlBegin{
				CommandID: p.CommandID, Actor: actor, Target: seam.LiveControlTarget{OperationID: p.OperationID}, Action: p.Action,
				Text: p.Text, JobID: p.JobID, WaiterID: p.WaiterID})
		} else {
			command, err = control.ReadLiveControl(ctx, actor, p.CommandID)
		}
		// Settlement can fail after issue. Preserve the canonical command next to
		// the fixed error instead of discarding it through generic replyError.
		if command.CommandID != "" {
			reply.Command = &command
		}
	case SchemaLiveControlHistory:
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
			reply.Receipts = &receipts
		}
	}
	return reply, err
}

func decodeLiveControl(env Envelope) (liveControlPayload, error) {
	var p liveControlPayload
	if len(env.Payload) > 1<<20 || !utf8.Valid(env.Payload) {
		return p, errors.New("Worker control payload exceeds 1 MiB or contains invalid UTF-8.")
	}
	d := json.NewDecoder(bytes.NewReader(env.Payload))
	d.DisallowUnknownFields()
	if d.Decode(&p) != nil || d.Decode(&struct{}{}) != io.EOF {
		return p, errors.New("Malformed worker control payload.")
	}
	var fields map[string]json.RawMessage
	if json.Unmarshal(env.Payload, &fields) != nil || fields == nil {
		return p, errors.New("Worker control payload must be an object.")
	}
	allowed := map[string]bool{}
	switch env.SchemaVersion {
	case SchemaLiveControlQuery:
		allowed["operation_id"] = true
		if strings.TrimSpace(string(p.OperationID)) == "" {
			return p, errors.New("Worker control query requires operation_id.")
		}
	case SchemaLiveControlRead:
		allowed["command_id"] = true
		if strings.TrimSpace(string(p.CommandID)) == "" {
			return p, errors.New("Worker control read requires command_id.")
		}
	case SchemaLiveControlHistory:
		allowed["operation_id"], allowed["usage_attempt_id"], allowed["limit"] = true, true, true
		if strings.TrimSpace(string(p.OperationID)) == "" {
			return p, errors.New("Worker control history requires operation_id.")
		}
		if _, present := fields["limit"]; present && (p.Limit == nil || *p.Limit < 1 || *p.Limit > seam.LiveControlMaxHistory) {
			return p, errors.New("Worker control history limit must be between 1 and 128.")
		}
	case SchemaLiveControlCommand:
		allowed["operation_id"] = true
		if strings.TrimSpace(string(p.OperationID)) == "" {
			return p, errors.New("Worker control requires operation_id.")
		}
		allowed["command_id"], allowed["action"] = true, true
		if strings.TrimSpace(string(p.CommandID)) == "" {
			return p, errors.New("Worker control mutation requires command_id.")
		}
		switch p.Action {
		case seam.LiveControlSteer:
			allowed["text"] = true
			if strings.TrimSpace(p.Text) == "" || !utf8.ValidString(p.Text) || len(p.Text) > seam.LiveControlMaxTextBytes {
				return p, errors.New("Steer text must be nonblank UTF-8 and at most 64 KiB.")
			}
		case seam.LiveControlDetach:
			allowed["job_id"], allowed["waiter_id"] = true, true
			if p.JobID == "" && p.WaiterID == "" {
				return p, errors.New("Worker control detach requires job_id or waiter_id.")
			}
		case seam.LiveControlStop:
		default:
			return p, errors.New("Worker control action must be stop, steer, or detach.")
		}
	default:
		return p, errors.New("Unsupported worker control schema.")
	}
	for field := range fields {
		if !allowed[field] {
			return p, errors.New("Worker control field is not allowed for this schema or action.")
		}
	}
	return p, nil
}
