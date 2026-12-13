package providerhost

import (
	"context"
	"strconv"

	"github.com/jeffpierce/gormlin/internal/config"
	"github.com/jeffpierce/gormlin/internal/modeldiscovery"
	"github.com/jeffpierce/gormlin/internal/provider/compatinfo"
	"github.com/jeffpierce/gormlin/internal/providerconfig"
	"github.com/jeffpierce/gormlin/internal/seam"
)

// Administrative attempts keep their real command identity, with no invented
// conversation, agent or binding. The ordinary shared store still runs dispatch
// and policy guards and every selected count/time/money ceiling at admission.
func (a *AccountAdmin) probeUsage(ctx context.Context, snapshot config.Snapshot, route providerconfig.Route, request seam.ProviderAccountUpdate,
	cred seam.HTTPCredentialHandle) (*compatinfo.ProbeUsage, error) {
	return a.routeUsage(ctx, snapshot, route, request, cred, "compatibility_probe")
}

// routeUsage is the usage attribution of one request to route for
// request.Model, under purpose ("compatibility_probe", "palace_embedding").
func (a *AccountAdmin) routeUsage(ctx context.Context, snapshot config.Snapshot, route providerconfig.Route, request seam.ProviderAccountUpdate,
	cred seam.HTTPCredentialHandle, purpose string) (*compatinfo.ProbeUsage, error) {
	if a.resources.Usage == nil {
		return nil, accountError(seam.CodeRouteUnavailable, "account_probe_usage_unavailable")
	}
	payer, _, err := providerconfig.EffectiveRoutePolicy(route, snapshot.Config.Providers.Desired.Bindings)
	if err != nil {
		return nil, accountError(seam.CodeConfigInvalid, "account_probe_payer_unqualified")
	}
	coordinate := seam.RouteModelCoordinate{RouteModelIntent: seam.RouteModelIntent{
		AccountID: seam.OpaqueID(route.AccountID), RouteInstanceID: seam.OpaqueID(route.ID), RouteTypeID: seam.OpaqueID(route.TypeID),
		RouteGeneration: snapshot.Config.Providers.RouteGenerations[route.ID], ConfigurationRevision: snapshot.Revision,
		CredentialReference: cred.ReferenceID(), CredentialGeneration: cred.Generation(), BillingLaneID: seam.OpaqueID(payer),
		VendorModelID: request.Model, ExecutionMode: seam.ExecutionModeOrdinary,
	}, ObservationProvenance: seam.RouteModelObservationUnavailable}
	// A probe is a request to the route: it carries the class every request
	// to it does (config.RouteModelRequestMetadata).
	listed, listingRead := a.routeListing(ctx, snapshot.Revision, coordinate.RouteModelIntent)
	metadata, decision, err := config.RouteModelRequestMetadata(snapshot.Config, coordinate.RouteModelIntent, listed, listingRead)
	if err != nil {
		return nil, accountError(seam.CodeConfigInvalid, "account_probe_usage_target_unqualified")
	}
	if decision != nil && a.log != nil {
		a.log.Debug("openai-compat probe request class resolved", append([]any{"module", "providerhost", "command_id", request.CommandID,
			"account_id", route.AccountID, "route_instance_id", route.ID, "billing_lane_id", payer}, decision.LogAttrs()...)...)
	}
	source := ""
	for _, ref := range snapshot.Config.Providers.Desired.Credentials {
		if ref.ID == route.CredentialID {
			source = ref.SourceID
		}
	}
	if source == "" {
		return nil, accountError(seam.CodeConfigInvalid, "account_probe_source_unqualified")
	}
	auth := string(cred.AuthClass())
	attr := seam.UsageAttribution{Purpose: purpose, ReplyMaxTokens: 64,
		OperationID: request.CommandID, CommandID: request.CommandID, TraceID: request.CommandID,
		RequestedBinding: coordinate.BindingProjection(), SelectedBinding: coordinate.BindingProjection(), SelectedRouteModel: &coordinate,
		Metadata: metadata, CredentialReferenceID: cred.ReferenceID(), CredentialGeneration: cred.Generation(), CredentialSource: source,
		EffectiveAuthSource: &auth, AuthEvidenceClass: "observed", ConfigRevision: seam.ConfigRevisionString(strconv.FormatUint(snapshot.Revision, 10))}
	if err := config.ValidateUsageBinding(snapshot.Config, attr); err != nil {
		return nil, accountError(seam.CodeConfigInvalid, "account_probe_usage_target_unqualified")
	}
	return &compatinfo.ProbeUsage{Writer: a.resources.Usage, Attribution: attr}, nil
}

// routeListing is the last model listing read for the route in this process,
// and whether one was.
func (a *AccountAdmin) routeListing(ctx context.Context, revision uint64, route seam.RouteModelIntent) ([]seam.ProviderModel, bool) {
	if a.resources == nil || a.resources.ModelDiscovery == nil {
		return nil, false
	}
	observed, err := a.resources.ModelDiscovery.ReadRoute(ctx, revision, modeldiscovery.RouteCoordinate{AccountID: route.AccountID,
		RouteInstanceID: route.RouteInstanceID, RouteTypeID: route.RouteTypeID, RouteGeneration: route.RouteGeneration,
		CredentialReference: route.CredentialReference})
	if err != nil || observed.LastSuccess == nil {
		return nil, false
	}
	return observed.LastSuccess.Models, true
}
