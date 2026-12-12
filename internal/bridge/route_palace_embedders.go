package bridge

import (
	"context"
	"log/slog"

	"github.com/jeffpierce/gormlin/internal/seam"
)

func init() {
	schemaTable[KindQuery][seam.PalaceEmbeddersSchema] = struct{}{}
	schemaTable[KindReply][seam.PalaceEmbeddersSchema] = struct{}{}
}

// routePalaceEmbedders answers the Admin embedder drop-down: embedding models
// on the local Ollama and on each OpenAI-compatible account. The listing
// reaches the network, so it runs on the diagnostic lane.
func (r *Router) routePalaceEmbedders(env Envelope, deps Deps, log *slog.Logger) {
	if deps.PalaceEmbedders == nil || deps.Lanes == nil {
		r.replyError(env, seam.CodeRouteUnavailable, "Embedder listing is unavailable on this host.", log)
		return
	}
	if env.Kind != KindQuery {
		r.replyError(env, seam.CodeBridgeUnknownSchema, "Embedder listing accepts a query message.", log)
		return
	}
	var request seam.PalaceEmbeddersRequest
	if !decodeDiscovery(env.Payload, &request) {
		r.replyError(env, seam.CodeProtocolUnqualified, "Embedder listing takes no request fields.", log)
		return
	}
	ok, rejection := deps.Lanes.SubmitRequest(seam.LaneDiagnostic, env, func(ctx context.Context) {
		reply, err := deps.PalaceEmbedders.ListPalaceEmbedders(ctx)
		if err != nil {
			r.replyTypedError(env, err, seam.CodeRouteUnavailable, "The embedder list could not be read.", log)
			return
		}
		kind, payload := OutboundWire(KindReply, seam.PalaceEmbeddersSchema, env.CorrelationID, reply)
		r.post(kind, payload, env.CorrelationID)
	})
	if !ok {
		r.replyRejection(env, rejection, log)
	}
}
