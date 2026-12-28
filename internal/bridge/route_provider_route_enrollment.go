package bridge

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"

	"github.com/jeffpierce/gormlin/internal/seam"
)

// Route enrollment publishes account, payer, credential, and route without a
// model. The legacy binding enrollment route remains available for old callers.
func init() {
	schemaTable[KindCommand][seam.ProviderRouteEnrollmentSchema] = struct{}{}
	schemaTable[KindReply][seam.ProviderRouteEnrollmentSchema] = struct{}{}
}

func (r *Router) routeProviderRouteEnrollment(env Envelope, deps Deps, log *slog.Logger) {
	if env.Kind != KindCommand {
		r.replyError(env, CodeBridgeUnknownSchema, "Provider route enrollment requires a command.", log)
		return
	}
	if deps.RouteEnrollmentAdmin == nil || deps.Lanes == nil || deps.Endpoint == nil {
		r.replyError(env, seam.CodeRouteUnavailable, "Provider route enrollment is unavailable for this host endpoint.", log)
		return
	}
	endpoint := *deps.Endpoint
	operations, tracked := deps.RouteEnrollmentAdmin.(seam.ProviderConnectionOperations)
	var control seam.ConnectionCancelRequest
	if decodeAPIKey(env.Payload, &control) && control.Action == "cancel" && control.CommandID != "" {
		if !tracked {
			r.replyError(env, seam.CodeRouteUnavailable, "Provider connection cancellation is unavailable.", log)
			return
		}
		ok, rejection := deps.Lanes.SubmitRequest(seam.LaneCancel, env, func(ctx context.Context) {
			reply, err := operations.CancelConnection(ctx, control.CommandID, endpoint)
			if err != nil {
				code, message := providerEnrollmentError(err)
				r.replyTypedError(env, err, code, message, log)
				return
			}
			if reply.Status == seam.ConnectionCancelNotRunning && deps.Lanes.alreadyDone(control.CommandID) {
				reply.Status = seam.ConnectionCancelApplied
			}
			kind, payload := OutboundWire(KindReply, seam.ProviderRouteEnrollmentSchema, env.CorrelationID, reply)
			r.post(kind, payload, env.CorrelationID)
		})
		if !ok {
			r.replyRejection(env, rejection, log)
		}
		return
	}
	request, err := decodeProviderRouteEnrollment(env.Payload)
	if err != nil {
		r.replyError(env, seam.CodeProtocolUnqualified, "Provider route enrollment fields are invalid.", log)
		return
	}
	operation := context.Background()
	finish := func() {}
	if tracked {
		operation, finish = operations.TrackConnection(request.CommandID, endpoint)
	}
	env.cancelCleanup = finish
	job := func(ctx context.Context) {
		defer finish()
		callCtx, cancel := context.WithCancel(ctx)
		stop := context.AfterFunc(operation, cancel)
		defer stop()
		defer cancel()
		if operation.Err() != nil {
			cancel()
		}
		reply, callErr := deps.RouteEnrollmentAdmin.EnrollProviderRoute(callCtx, request, endpoint)
		if callErr != nil {
			code, message := providerEnrollmentError(callErr)
			log.Warn("provider route enrollment refused", "module", "config", "receipt", true,
				"command_id", request.CommandID, "account_id", request.AccountID,
				"route_instance_id", request.RouteInstanceID,
				"code", code, "cause_type", providerEnrollmentCause(callErr))
			r.replyTypedError(env, callErr, code, message, log)
			return
		}
		log.Info("provider route enrollment confirmed", "module", "config", "receipt", true,
			"command_id", request.CommandID, "receipt_id", reply.ReceiptID,
			"account_id", reply.AccountID, "route_instance_id", reply.RouteInstanceID,
			"revision", reply.ResultingRevision)
		kind, payload := OutboundWire(KindReply, seam.ProviderRouteEnrollmentSchema, env.CorrelationID, reply)
		r.post(kind, payload, env.CorrelationID)
	}
	if ok, rejection := deps.Lanes.SubmitRecoveryRequest(seam.LaneCommand, env, job); !ok {
		finish()
		r.replyRejection(env, rejection, log)
	}
}

func decodeProviderRouteEnrollment(raw json.RawMessage) (seam.ProviderRouteEnrollment, error) {
	var request seam.ProviderRouteEnrollment
	if len(raw) == 0 || len(raw) > providerEnrollmentPayloadLimit {
		return request, errors.New("payload_size")
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&request); err != nil {
		return request, err
	}
	var extra any
	if err := decoder.Decode(&extra); err != io.EOF {
		return request, errors.New("trailing_json")
	}
	for _, value := range []string{string(request.CommandID), request.RouteTypeID, request.AccountID,
		request.AccountLabel, request.AccountPurpose, request.BillingLaneID, request.BillingLaneLabel,
		request.RouteInstanceID, request.RouteLabel, request.CredentialSourceID, request.CredentialReferenceID} {
		if !enrollmentText(value, 256, true) {
			return request, errors.New("text_bounds")
		}
	}
	if request.CredentialSourceKind != "" ||
		!enrollmentText(request.BaseURL, 2048, true) ||
		!enrollmentText(request.EnvironmentName, 256, false) ||
		!enrollmentText(request.NativeExecutable, 2048, false) {
		return request, errors.New("source_invalid")
	}
	if request.ExecutionMode == "" {
		request.ExecutionMode = seam.ExecutionModeOrdinary
	}
	if !request.ExecutionMode.Valid() {
		return request, errors.New("execution_mode_invalid")
	}
	return request, nil
}
