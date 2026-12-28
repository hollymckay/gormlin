package bridge

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"

	"github.com/jeffpierce/gormlin/internal/onboardingkey"
	"github.com/jeffpierce/gormlin/internal/seam"
)

func init() {
	schemaTable[KindCommand][seam.OnboardingAPIKeySchema] = struct{}{}
	schemaTable[KindReply][seam.OnboardingAPIKeySchema] = struct{}{}
}

// RouteOnboardingAPIKey accepts one Connect mutation; secret never reaches logs.
func (r *Router) RouteOnboardingAPIKey(env Envelope, handler seam.OnboardingAPIKey, endpoint *seam.SurfaceEndpoint, lanes *Lanes, log *slog.Logger) {
	if handler == nil || endpoint == nil || lanes == nil {
		r.replyError(env, seam.CodeRouteUnavailable, "API-key connection is unavailable for this host endpoint.", log)
		return
	}
	var control seam.ConnectionCancelRequest
	if env.Kind == KindCommand && decodeAPIKey(env.Payload, &control) && control.Action == "cancel" && control.CommandID != "" {
		ok, rejection := lanes.SubmitRequest(seam.LaneCancel, env, func(ctx context.Context) {
			reply, err := handler.Cancel(ctx, control.CommandID)
			if err != nil {
				code, message := apiKeyError(err)
				r.replyTypedError(env, err, code, message, log)
				return
			}
			if reply.Status == seam.ConnectionCancelNotRunning && lanes.alreadyDone(control.CommandID) {
				reply.Status = seam.ConnectionCancelApplied
			}
			kind, payload := OutboundWire(KindReply, seam.OnboardingAPIKeySchema, env.CorrelationID, reply)
			r.post(kind, payload, env.CorrelationID)
		})
		if !ok {
			r.replyRejection(env, rejection, log)
		}
		return
	}
	var request seam.APIKeyConnectRequest
	if env.Kind != KindCommand || !decodeAPIKey(env.Payload, &request) || request.Action != "connect" || !validAPIKeyConnect(request) {
		r.replyError(env, seam.CodeProtocolUnqualified, "API-key Connect requires a complete selected command.", log)
		return
	}
	operation, finish := handler.Track(request.CommandID)
	env.cancelCleanup = finish
	ok, rejection := lanes.SubmitRecoveryRequest(seam.LaneCommand, env, func(ctx context.Context) {
		defer finish()
		callCtx, cancel := context.WithCancel(ctx)
		stop := context.AfterFunc(operation, cancel)
		defer stop()
		defer cancel()
		if operation.Err() != nil {
			cancel()
		}
		reply, err := handler.Connect(callCtx, request)
		request.Secret = ""
		if err != nil {
			code, message := apiKeyError(err)
			r.replyTypedError(env, err, code, message, log)
			return
		}
		kind, payload := OutboundWire(KindReply, seam.OnboardingAPIKeySchema, env.CorrelationID, reply)
		r.post(kind, payload, env.CorrelationID)
	})
	if !ok {
		finish()
		r.replyRejection(env, rejection, log)
	}
}
func decodeAPIKey(raw []byte, target any) bool {
	if len(raw) > 64*1024 {
		return false
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	return decoder.Decode(target) == nil && decoder.Decode(&struct{}{}) == io.EOF
}

func apiKeyError(err error) (seam.Code, string) {
	if errors.Is(err, context.Canceled) {
		return seam.CodeCancelled, "Provider connection was cancelled. A committed connection is preserved."
	}
	var provider seam.TypedError
	if errors.As(err, &provider) {
		return provider.Code, provider.Message
	}
	var providerPointer *seam.TypedError
	if errors.As(err, &providerPointer) && providerPointer != nil {
		return providerPointer.Code, providerPointer.Message
	}
	var typed *onboardingkey.Error
	if errors.As(err, &typed) {
		switch typed.Cause {
		case "request_invalid", "provider_unsupported", "inventory_invalid":
			return seam.CodeProtocolUnqualified, typed.Message
		case "configuration_stale":
			return seam.CodeConfigStale, typed.Message
		case "command_replay_conflict":
			return seam.CodeConfigConflict, typed.Message
		case "operation_not_found":
			return seam.CodeRouteUnavailable, "api_key_receipt_not_found"
		}
	}
	return seam.CodeRouteUnavailable, err.Error()
}
