package bridge

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"time"

	"github.com/jeffpierce/gormlin/internal/seam"
)

type conversationSubmit func(seam.AdmissionLane, Envelope, func(context.Context)) (bool, *seam.Rejection)

// conversationLane picks the admission lane and the submit for one
// conversation request. Where it runs decides what it can be stuck behind. A
// conversation command on the plain submit (a plain inbox submit, a model
// change, a rename) joins the conversation's queue under the key ConversationKey
// (defaultLaneKey reads conversation_id from the payload), so it stays in order
// with a send to that conversation and waits for nothing in another one.
func conversationLane(env Envelope, lanes *Lanes) (seam.AdmissionLane, conversationSubmit) {
	lane := seam.LaneDiagnostic
	if env.Kind == KindCommand {
		lane = seam.LaneCommand
	}
	submit := conversationSubmit(lanes.SubmitRequest)
	switch env.SchemaVersion {
	case SchemaConversationCatalog, SchemaConversationArchive, SchemaConversationDelete, SchemaConversationBranch:
		// The conversation list is a state read, but the first one in a
		// process parses every transcript; an archive or delete applies after
		// a reply running in the conversation finishes; a branch copies the
		// whole history it is given. Each runs at once on its own goroutine, so
		// page reads, UI receipts and other commands (a send, a stop's
		// follow-up) never queue behind it.
		submit = lanes.SubmitRecoveryRequest
	case SchemaConversationHydrate, SchemaConversationHistory, SchemaConversationFrames:
		// The open chat's own reads. They touch only mutex-guarded state
		// (frame book, dispatch journal, attachments, TranscriptFiles, model
		// choice shard) that running turns already write concurrently, so
		// they run at once instead of behind a goal read.
		submit = lanes.SubmitRecoveryRequest
	case SchemaConversationStop:
		// The operator takes control: Stop runs at once on the control lane,
		// at once on its own goroutine, so it never waits behind a send, a goal command,
		// a diagnostic read or an earlier stop.
		lane = seam.LaneCancel
		submit = lanes.SubmitRecoveryRequest
	case SchemaInboxSubmit:
		// Send now (mode interrupt) jumps the queue the same way Stop does.
		// A plain submit keeps its place in the conversation's queue, behind the sends before it.
		if inboxSubmitMode(env) == "interrupt" {
			lane = seam.LaneCancel
			submit = lanes.SubmitRecoveryRequest
		}
	}
	return lane, submit
}

// inboxSubmitMode reads only the mode of an inbox submit, to pick its lane.
// A malformed payload reads as "" and is refused by the handler as before.
func inboxSubmitMode(env Envelope) string {
	var head struct {
		Mode string `json:"mode"`
	}
	_ = json.Unmarshal(env.Payload, &head)
	return head.Mode
}

// runConversation is the lane job for one conversation request: it runs the
// request, replies, and writes the receipt the schema owes.
func (r *Router) runConversation(ctx context.Context, env Envelope, deps Deps, log *slog.Logger, lane seam.AdmissionLane, admittedAt time.Time) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	startedAt := time.Now()
	queue := startedAt.Sub(admittedAt)
	var body any
	var err error
	if env.SchemaVersion == SchemaConversationStop {
		body, err = conversationStopRequest(ctx, env, deps, log, lane, queue)
	} else if env.SchemaVersion == SchemaInboxSubmit && lane == seam.LaneCancel {
		body, err = conversationRequest(ctx, env, deps, log)
		log.Info("conversation send now served", "module", string(seam.ModuleBridge), "receipt", true,
			"lane", string(lane), "queue_ms", queue.Milliseconds(), "serve_ms", time.Since(startedAt).Milliseconds(),
			"outcome", sendNowOutcome(err))
	} else {
		body, err = conversationRequest(ctx, env, deps, log)
	}
	read := time.Since(startedAt)
	if err != nil {
		if env.SchemaVersion == SchemaConversationHydrate {
			logAttachRefused(log, env, err, queue, read)
		} else if env.SchemaVersion == SchemaConversationHistory {
			logConversationHistoryRefused(log, env, deps, err, queue, read)
		}
		message := err.Error()
		if env.SchemaVersion == SchemaInboxSubmit {
			switch sendTypedError(err).UnderlyingCause.Type {
			case "inbox_item_identity_conflict":
				message = "Gormlin refused this send because it conflicts with a saved message."
			case "inbox_rehome_pending":
				message = "This message is pending."
			}
		}
		r.replyTypedError(env, err, seam.CodeRouteUnavailable, message, log)
		return
	}
	kind, payload := OutboundWire(KindReply, env.SchemaVersion, env.CorrelationID, body)
	r.post(kind, payload, env.CorrelationID)
	if reply, ok := body.(seam.ConversationHydrationReply); ok {
		logAttachServed(log, reply, payload, queue, read)
		if r.viewerFrames != nil {
			r.viewerFrames.watch(reply)
		}
	} else if frames, ok := body.(seam.ConversationFramePage); ok {
		if r.viewerFrames != nil {
			r.viewerFrames.watchFramesRead(env, frames, log)
		}
	} else if page, ok := body.(seam.ConversationHistoryPage); ok {
		logConversationHistoryServed(log, env, deps, page, payload, queue, read)
	}
}

func sendNowOutcome(err error) string {
	if err != nil {
		return "error: " + err.Error()
	}
	return "submitted"
}

// conversationStopRequest decides one Stop press and logs the decision on
// every press, including "nothing is running" and refusals.
func conversationStopRequest(ctx context.Context, env Envelope, deps Deps, log *slog.Logger, lane seam.AdmissionLane, queue time.Duration) (any, error) {
	var request seam.ConversationStopRequest
	started := time.Now()
	decide := func(outcome seam.CancelOutcome, target seam.OpaqueID, intent seam.InboxStopIntent, err error) {
		attrs := []any{"module", string(seam.ModuleBridge), "receipt", true, "conversation_id", request.ConversationID,
			"outcome", outcome, "asked_operation_id", request.OperationID, "target_operation_id", target, "intent", intent, "lane", string(lane), "queue_ms", queue.Milliseconds(), "serve_ms", time.Since(started).Milliseconds()}
		if err != nil {
			log.Warn("conversation stop decided", append(attrs, "cause", typedCode(err, seam.CodeRouteUnavailable), "error", err.Error())...)
			return
		}
		log.Info("conversation stop decided", attrs...)
	}
	if err := json.Unmarshal(env.Payload, &request); err != nil {
		err = seam.TypedError{Code: seam.CodeProtocolUnqualified, Message: "Malformed conversation stop request."}
		decide("malformed", "", "", err)
		return nil, err
	}
	authority, ok := deps.Authority.(inboxAuthority)
	if !ok {
		err := errors.New("conversation inbox is unavailable")
		decide("unavailable", "", request.Intent, err)
		return nil, err
	}
	request.Endpoint = *deps.Endpoint
	// Stop is addressed by conversation alone; the attachment the page holds
	// (if any) plays no part in it.
	coord := seam.AttachmentCoordinate{Endpoint: request.Endpoint, ConversationID: request.ConversationID}
	outcome, target, intent, err := authority.StopConversation(ctx, coord, request.Intent, request.OperationID)
	decide(outcome, target, intent, err)
	return seam.ConversationStopReply{Outcome: outcome, OperationID: target}, err
}
