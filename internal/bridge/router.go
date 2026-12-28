package bridge

import (
	"context"
	"encoding/json"
	"fmt"
	"github.com/jeffpierce/gormlin/internal/hostwire"
	"github.com/jeffpierce/gormlin/internal/seam"
	"log/slog"
	"sync"
	"sync/atomic"
)

type Router struct {
	ch  seam.PageChannel
	log *slog.Logger
	// lanesRef is read by every reply (postTo) and set once the normal session publishes: always
	// through lanesNow/setLanes, never the field, so a reply racing Publish is safe.
	lanesRef atomic.Pointer[Lanes]

	viewerFrames    *viewerFrameStream
	stateOnce       sync.Once
	state           *statePublisher
	similarityOnce  sync.Once
	similarityTasks *similarityTasks
}

// StateSource is a state owner that reports topic changes to the sink it is given.
type StateSource interface {
	SetStateChangeSink(seam.StateChangeSink)
}

// StateChanges returns the router's sink for pushed state topics.
func (r *Router) StateChanges() seam.StateChangeSink {
	r.stateOnce.Do(func() {
		r.state = newStatePublisher(r.ch, r.log)
		r.state.viewerFrames = r.viewerFrames
	})
	return r.state
}

// Attach registers ch.OnPageMessage and returns the Router that owns
// PostReady. Every inbound page message is decoded, schema-checked, and
// routed onto exactly one admission lane; a decode failure, an unknown
// schema, or a lane rejection all reply with a typed gormlin.bridge.error.v1
// instead of dropping the message silently.
func Attach(ch seam.PageChannel, deps Deps) *Router {
	log := deps.Log
	if log == nil {
		log = slog.Default()
	}
	r := &Router{ch: ch, log: log}
	r.setLanes(deps.Lanes)
	r.subscribeBrowserExtensions(deps)
	ch.OnPageMessage(func(kind string, raw json.RawMessage) {
		r.handle(kind, raw, deps)
	})
	return r
}

// PostReady posts gormlin.host.ready.v1 with a fresh correlation id. ready is
// the payload the join built; Router composes no field of it itself.
func (r *Router) PostReady(ready hostwire.HostReady) error {
	corr := string(seam.NewOpaqueID())
	kind, payload := OutboundWire(KindEvent, hostwire.SchemaHostReady, corr, ready)
	return r.postState(kind, payload, corr)
}

// handle is the OnPageMessage callback body. Page content is untrusted input
// (doc.go): Decode validates kind and raw before anything acts on either.
func (r *Router) handle(kind string, raw json.RawMessage, deps Deps) {
	var epoch context.Context
	if deps.Lanes != nil {
		epoch = deps.Lanes.requestEpoch()
	}
	env, err := Decode(kind, raw)
	if err != nil {
		code := typedCode(err, CodeBridgeUnknownSchema)
		r.log.Warn("bridge: decode failed", "module", string(seam.ModuleBridge),
			"kind", kind, "error_type", fmt.Sprintf("%T", err), "error", err.Error())
		replyKind, payload := ErrorReply("", code, err.Error(), Envelope{})
		r.post(replyKind, payload, "")
		return
	}
	if deps.Lanes != nil {
		env = deps.Lanes.captureRequestFrom(env, epoch)
	}
	r.handleEnvelope(env, deps)
}

func (r *Router) handleEnvelope(env Envelope, deps Deps) {
	if deps.Lanes != nil {
		var finish func()
		var admitted bool
		env, finish, admitted = deps.Lanes.beginRequest(env)
		if !admitted {
			if deps.Lanes.HostShutdownStarted() {
				r.replyHostShutdownCancellation(env, r.log)
			} else {
				r.replyError(env, seam.CodeCancelled, "The application is closing.", r.log)
			}
			return
		}
		defer finish()
	}
	env.cancelReply = func() {
		r.replyError(env, seam.CodeCancelled, "The request was cancelled before its effect started.", r.log)
	}
	module := seam.ModuleBridge
	if deps.Lanes != nil {
		poll := pollingQuery(env)
		if poll {
			module = seam.ModulePoll
		}
		// The lane's hold receipt names the request's schema (lanes_hold.go).
		deps.Lanes.MarkReceived(env.CorrelationID, env.SchemaVersion, poll)
		defer deps.Lanes.ReleaseMark(env.CorrelationID)
	}
	log := newRouteLogger(r.log, string(module), env.CorrelationID)
	// Every request logs one receive line, so it is Debug; a request that fails
	// or runs long is reported by its route and by the lane hold receipt.
	log.Debug("bridge: receive", "kind", env.Kind, "schema", env.SchemaVersion, "bytes", len(env.Payload))
	if !KnownSchema(env.Kind, env.SchemaVersion) {
		typed := UnknownSchemaError(env)
		log.Warn("bridge: unknown schema", "schema", env.SchemaVersion, "error_type", "unknown_schema")
		r.replyError(env, typed.Code, typed.Message, log)
		return
	}
	if r.answerRepeat(env, log) {
		return
	}
	if isConversationSchema(env.SchemaVersion) {
		r.routeConversation(env, deps, log)
		return
	}
	// The route table is router_routes.go, a named split at this boundary. A
	// schema KnownSchema admitted that no route claims falls through below.
	if route := r.routeFor(env.SchemaVersion); route != nil {
		route(env, deps, log)
		return
	}
	// KnownSchema reported this schema but no route claims it: an integration
	// gap, not a silent drop.
	typed := UnknownSchemaError(env)
	log.Warn("bridge: schema known but unrouted", "schema", env.SchemaVersion)
	r.replyError(env, typed.Code, typed.Message, log)
}

// routeSend admits gormlin.message.send.v1 to the command lane and calls
// Authority.Send with a page-bound sink so accepted/stream/result flow back
// in emission order.
func (r *Router) routeSend(env Envelope, deps Deps, log *slog.Logger) {
	var cmd seam.SendCommand
	if err := json.Unmarshal(env.Payload, &cmd); err != nil {
		log.Warn("bridge: send payload decode failed", "error_type", "payload_decode", "error", err.Error())
		r.replyError(env, seam.CodeProtocolUnqualified, "malformed send payload: "+err.Error(), log)
		return
	}
	log.Info("bridge: route", "lane", seam.LaneCommand)
	if deps.Endpoint != nil {
		if err := validatePageSendBinding(cmd); err != nil {
			r.replyTypedError(env, err, seam.CodeConfigInvalid, err.Error(), log)
			return
		}
	}
	// Two sends to one conversation must reach Authority.Send in the order the
	// page sent them (message sequence, conversation head); a send to another
	// conversation shares nothing with them, so the key is the conversation. A send that names none is
	// ordered with other such sends (Authority.Send refuses it; it still must not race its neighbours).
	key := ConversationKey(cmd.ConversationID)
	if key == "" {
		key = routeKey(SchemaMessageSend)
	}
	ok, rej := deps.Lanes.SubmitKeyedRequest(seam.LaneCommand, key, env, func(ctx context.Context) {
		if err := bindSendOrigin(ctx, deps, log, &cmd); err != nil {
			r.replyTypedError(env, err, seam.CodeAttachmentStale, err.Error(), log)
			return
		}
		sink := NewPageSink(r.ch, env.CorrelationID, r.log)
		if _, err := deps.Authority.Send(ctx, cmd, sink); err != nil {
			code, message, cause, reason := sendFailurePresentation(err)
			log.Warn("bridge: send authority error", "error_type", fmt.Sprintf("%T", err), "code", code, "reason", reason, "correlation_id", env.CorrelationID)
			r.replyErrorCause(env, code, message, cause, log)
		}
	})
	if !ok {
		r.replyRejection(env, rej, log)
	}
}

// routeCancel admits a gormlin.message.cancel.v1 to the cancel lane (no key:
// it runs at once, behind no other request) and replies with the honest CancelOutcome once Authority.Cancel returns.
func (r *Router) routeCancel(env Envelope, deps Deps, log *slog.Logger) {
	var payload seam.MessageCancelRequest
	if err := json.Unmarshal(env.Payload, &payload); err != nil {
		log.Warn("bridge: cancel payload decode failed", "error_type", "payload_decode", "error", err.Error())
		r.replyError(env, seam.CodeProtocolUnqualified, "malformed cancel payload: "+err.Error(), log)
		return
	}
	log.Info("bridge: route", "lane", seam.LaneCancel, "target_operation_id", payload.TargetOperationID)
	ok, rej := deps.Lanes.SubmitRequest(seam.LaneCancel, env, func(ctx context.Context) {
		outcome, err := deps.Authority.Cancel(seam.WithCancelActor(ctx, seam.CancelActorOperator, "message.cancel"), payload.TargetOperationID)
		if err != nil {
			log.Error("bridge: cancel authority error", "error_type", "transport", "error", err.Error(), "target_operation_id", payload.TargetOperationID)
			r.replyError(env, seam.CodeRouteUnavailable, err.Error(), log)
			return
		}
		kind, out := OutboundWire(KindReply, SchemaMessageCancel, env.CorrelationID,
			seam.MessageCancelReply{TargetOperationID: payload.TargetOperationID, Outcome: outcome})
		log.Info("bridge: reply", "schema", SchemaMessageCancel, "target_operation_id", payload.TargetOperationID, "outcome", string(outcome))
		r.post(kind, out, env.CorrelationID)
	})
	if !ok {
		r.replyRejection(env, rej, log)
	}
}

func (r *Router) lanesNow() *Lanes  { return r.lanesRef.Load() }
func (r *Router) setLanes(l *Lanes) { r.lanesRef.Store(l) }
