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

const (
	SchemaPalaceIndexStart    = seam.SchemaPalaceIndexStart
	SchemaPalaceIndexStatus   = seam.SchemaPalaceIndexStatus
	SchemaPalaceIndexControl  = seam.SchemaPalaceIndexControl
	SchemaPalaceIndexEstimate = seam.SchemaPalaceIndexEstimate
)

func init() {
	schemaTable[KindCommand][SchemaPalaceIndexStart] = struct{}{}
	schemaTable[KindReply][SchemaPalaceIndexStart] = struct{}{}
	schemaTable[KindQuery][SchemaPalaceIndexStatus] = struct{}{}
	schemaTable[KindReply][SchemaPalaceIndexStatus] = struct{}{}
	schemaTable[KindCommand][SchemaPalaceIndexControl] = struct{}{}
	schemaTable[KindReply][SchemaPalaceIndexControl] = struct{}{}
	schemaTable[KindQuery][SchemaPalaceIndexEstimate] = struct{}{}
	schemaTable[KindReply][SchemaPalaceIndexEstimate] = struct{}{}
}

func decodePalaceIndex(raw []byte, target any) error {
	if len(raw) > 64<<10 {
		return errors.New("Palace index request exceeds the allowed size.")
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(target); err != nil {
		return errors.New("Palace index request fields are invalid.")
	}
	if err := decoder.Decode(&struct{}{}); err != io.EOF {
		return errors.New("Palace index request contains trailing JSON.")
	}
	return nil
}

func (r *Router) routePalaceIndex(env Envelope, deps Deps, log *slog.Logger) {
	if deps.PalaceIndex == nil || deps.Lanes == nil {
		r.replyError(env, seam.CodeRouteUnavailable, "Memory Bank index maintenance is unavailable.", log)
		return
	}
	lane := seam.LaneDiagnostic
	if env.Kind == KindCommand {
		lane = seam.LaneCommand
	}
	// Start can probe the embedding provider. Status and control remain on
	// their short lanes so they can observe or stop a preparing run.
	submit := deps.Lanes.SubmitRequest
	if env.SchemaVersion == SchemaPalaceIndexStart {
		submit = deps.Lanes.SubmitRecoveryRequest
	}
	ok, rejection := submit(lane, env, func(ctx context.Context) {
		ctx, cancel := context.WithCancel(ctx)
		defer cancel()
		var body any
		var err error
		switch env.SchemaVersion {
		case SchemaPalaceIndexStart:
			var request seam.PalaceIndexStart
			err = decodePalaceIndex(env.Payload, &request)
			if err == nil {
				body, err = deps.PalaceIndex.StartIndex(ctx, request)
			}
		case SchemaPalaceIndexStatus:
			var query seam.PalaceIndexQuery
			err = decodePalaceIndex(env.Payload, &query)
			if err == nil {
				body, err = deps.PalaceIndex.ReadIndex(ctx, query)
			}
		case SchemaPalaceIndexControl:
			var control seam.PalaceIndexControl
			err = decodePalaceIndex(env.Payload, &control)
			if err == nil {
				body, err = deps.PalaceIndex.ControlIndex(seam.WithCancelActor(ctx, seam.CancelActorOperator, "palace.index.control"), control)
			}
		case SchemaPalaceIndexEstimate:
			var query seam.PalaceIndexEstimateQuery
			err = decodePalaceIndex(env.Payload, &query)
			if err == nil {
				body, err = deps.PalaceIndex.EstimateIndex(ctx, query)
			}
		default:
			err = errors.New("unknown Palace index schema")
		}
		if err != nil {
			if errors.Is(err, context.Canceled) || errors.Is(ctx.Err(), context.Canceled) {
				r.replyError(env, seam.CodeCancelled, "The Palace index request was cancelled.", log)
				return
			}
			if errors.Is(err, context.DeadlineExceeded) || errors.Is(ctx.Err(), context.DeadlineExceeded) {
				r.replyError(env, seam.CodeRouteUnavailable, "The Palace index request timed out. Sending it again is safe.", log)
				return
			}
			code := typedCode(err, seam.CodeProtocolUnqualified)
			log.Warn("bridge: Palace index refused", "schema", env.SchemaVersion, "code", code)
			r.replyError(env, code, err.Error(), log)
			return
		}
		kind, payload := OutboundWire(KindReply, env.SchemaVersion, env.CorrelationID, body)
		r.post(kind, payload, env.CorrelationID)
	})
	if !ok {
		r.replyRejection(env, rejection, log)
	}
}
