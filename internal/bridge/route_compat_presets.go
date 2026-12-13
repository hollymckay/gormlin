package bridge

import (
	"log/slog"

	"github.com/jeffpierce/gormlin/internal/provider/compatdialect"
	"github.com/jeffpierce/gormlin/internal/seam"
)

func init() {
	schemaTable[KindQuery][seam.CompatPresetsSchema] = struct{}{}
	schemaTable[KindReply][seam.CompatPresetsSchema] = struct{}{}
}

// routeCompatPresets answers the static preset read. The data is compatdialect's
// own table, so the registration form in Admin and in first run cannot drift
// from the host's validation of the same kinds.
func (r *Router) routeCompatPresets(env Envelope, _ Deps, log *slog.Logger) {
	if env.Kind != KindQuery {
		r.replyError(env, seam.CodeBridgeUnknownSchema, "Compat presets accept a query message.", log)
		return
	}
	var request seam.CompatPresetsRequest
	if !decodeDiscovery(env.Payload, &request) {
		r.replyError(env, seam.CodeProtocolUnqualified, "Compat presets take no request fields.", log)
		return
	}
	reply := seam.CompatPresetsReply{SchemaVersion: seam.CompatPresetsSchema}
	for _, p := range compatdialect.FormPresets() {
		reply.Presets = append(reply.Presets, seam.CompatPreset{Kind: seam.CompatHostKind(p.Kind), Label: p.Label,
			BaseURL: p.BaseURL, PriceSource: seam.CompatPriceSource(p.PriceSource), ReadsPriceList: compatdialect.ListingStatesPrices(p.Kind),
			PublishedPrices: compatdialect.PublishedPriceVendor(p.Kind) != ""})
	}
	log.Debug("bridge: compat presets served", "module", string(seam.ModuleBridge), "schema", seam.CompatPresetsSchema,
		"correlation_id", env.CorrelationID, "presets", len(reply.Presets))
	kind, payload := OutboundWire(KindReply, seam.CompatPresetsSchema, env.CorrelationID, reply)
	r.post(kind, payload, env.CorrelationID)
}
