package providerhost

import (
	"context"
	"log/slog"
	"time"

	"github.com/jeffpierce/gormlin/internal/modeldiscovery"
	"github.com/jeffpierce/gormlin/internal/providerconfig"
	"github.com/jeffpierce/gormlin/internal/seam"
	"github.com/jeffpierce/gormlin/internal/usage"
)

// readinessSignal is one listing or reply outcome. at is for display only;
// order comes from seq (readiness_order.go).
type readinessSignal struct {
	at              time.Time
	ok              bool
	cause           string
	routeGeneration int
	source          readinessSource
	key             string
	seq             uint64
}

type readinessProjection struct {
	EvidenceRouteGeneration int
	CredentialGeneration    int64
	ListingSeq, ReplySeq    any
	OrderBasis              string
}

func (r *AdminReader) projectRouteReadiness(ctx context.Context, operationID seam.OpaqueID, revision uint64,
	desired providerconfig.Desired, routes []seam.ProviderTopologyRoute) {
	refs := make(map[string]providerconfig.CredentialReference, len(desired.Credentials))
	for _, reference := range desired.Credentials {
		refs[reference.ID] = reference
	}
	log := slog.Default()
	if r.resources != nil && r.resources.log != nil {
		log = r.resources.log
	}
	for i := range routes {
		route := &routes[i]
		projection := r.projectOneRouteReadiness(ctx, operationID, revision, refs, route)
		evidenceRouteGeneration := projection.EvidenceRouteGeneration
		cause := readinessCause(route)
		if evidenceRouteGeneration > 0 && evidenceRouteGeneration != route.Generation {
			cause = "evidence_carried_across_route_generation"
		}
		log.Debug("provider route readiness projected", "module", "providerhost", "operation_id", operationID,
			"configuration_revision", revision, "account_id", route.AccountID, "route_instance_id", route.ID,
			"route_type_id", route.TypeID, "route_generation", route.Generation,
			"credential_reference_id", route.CredentialID,
			"credential_generation", readinessCredentialGenerationValue(projection.CredentialGeneration),
			"evidence_route_generation", readinessRouteGenerationValue(evidenceRouteGeneration),
			"credential_evidence", route.Evidence.Credential, "last_listing_at", readinessLogValue(route.Evidence.LastListingAt),
			"last_listing_ok", readinessLogValue(route.Evidence.LastListingOK), "last_listing_model_count", readinessLogValue(route.Evidence.LastListingModels),
			"last_reply_at", readinessLogValue(route.Evidence.LastReplyAt), "last_reply_ok", readinessLogValue(route.Evidence.LastReplyOK),
			"listing_signal_seq", readinessOrderLogValue(projection.ListingSeq), "reply_signal_seq", readinessOrderLogValue(projection.ReplySeq),
			"order_basis", readinessOrderBasis(projection.OrderBasis), "decision", route.Readiness, "cause", cause, "readiness_cause", readinessCause(route))
	}
}

func (r *AdminReader) projectOneRouteReadiness(ctx context.Context, operationID seam.OpaqueID, revision uint64,
	refs map[string]providerconfig.CredentialReference, route *seam.ProviderTopologyRoute) readinessProjection {
	route.Evidence.Credential = seam.ProviderCredentialMissing
	if route.CredentialID == "" {
		setReadiness(route, seam.ProviderReadinessNeedsAttention, "Credential reference is not configured.")
		return readinessProjection{}
	}
	if _, configured := refs[route.CredentialID]; !configured {
		setReadiness(route, seam.ProviderReadinessNeedsAttention, "Credential reference is not configured.")
		return readinessProjection{}
	}
	if r.resources == nil || r.resources.Credentials == nil {
		route.Evidence.Credential = seam.ProviderCredentialFailed
		setReadiness(route, seam.ProviderReadinessNeedsAttention, "Credential status could not be read.")
		return readinessProjection{}
	}
	credential, err := r.resources.Credentials.ReadReferenceReadiness(ctx, operationID, route.CredentialID)
	if err != nil {
		route.Evidence.Credential = seam.ProviderCredentialFailed
		setReadiness(route, seam.ProviderReadinessNeedsAttention, "Credential status could not be read.")
		return readinessProjection{}
	}
	if !credential.Exists {
		route.Evidence.Credential = seam.ProviderCredentialMissing
		setReadiness(route, seam.ProviderReadinessNeedsAttention, "Credential is not resolved.")
		return readinessProjection{}
	}
	if credential.State == "failed" || credential.State == "resolved" && (credential.CurrentGeneration == nil || *credential.CurrentGeneration < 1) {
		route.Evidence.Credential = seam.ProviderCredentialFailed
		setReadiness(route, seam.ProviderReadinessNeedsAttention, "Credential resolution failed.")
		return readinessProjection{}
	}
	if credential.State != "resolved" {
		route.Evidence.Credential = seam.ProviderCredentialMissing
		setReadiness(route, seam.ProviderReadinessNeedsAttention, "Credential is not resolved.")
		return readinessProjection{}
	}
	route.Evidence.Credential = seam.ProviderCredentialResolved
	credentialGeneration := *credential.CurrentGeneration
	projection := readinessProjection{CredentialGeneration: credentialGeneration}

	signals := []readinessSignal{}
	listingReadFailed := false
	if route.Generation < 1 {
		// A configured route without a runtime generation has no route-scoped
		// discovery coordinate yet; that is not a failed evidence read.
	} else if r.resources.ModelDiscovery == nil {
		listingReadFailed = true
	} else {
		snapshot, readErr := r.resources.ModelDiscovery.ReadLatestRouteEvidence(ctx, revision, modeldiscovery.RouteCoordinate{
			AccountID: seam.OpaqueID(route.AccountID), RouteInstanceID: seam.OpaqueID(route.ID),
			RouteTypeID: seam.OpaqueID(route.TypeID), RouteGeneration: route.Generation,
			CredentialReference: seam.CredentialReferenceID(route.CredentialID),
		}, credentialGeneration)
		if readErr != nil {
			listingReadFailed = true
		} else if snapshot.Current {
			signal, count := listingSignal(snapshot)
			if signal != nil {
				signals = append(signals, *signal)
				route.Evidence.LastListingAt = timePointer(signal.at)
				ok := signal.ok
				route.Evidence.LastListingOK = &ok
				if ok {
					route.Evidence.LastListingModels = count
				}
			}
		}
	}

	useReadFailed := false
	if route.Generation < 1 {
		// No published route generation means there cannot be a matching use.
	} else if r.resources.Usage == nil {
		useReadFailed = true
	} else {
		attempt, readErr := r.resources.Usage.ReadLatestProviderRouteAttempt(ctx, operationID, usage.ProviderRouteAttemptCoordinate{
			AccountID: seam.OpaqueID(route.AccountID), RouteInstanceID: seam.OpaqueID(route.ID),
			RouteTypeID: seam.OpaqueID(route.TypeID), RouteGeneration: route.Generation,
			CredentialReferenceID: seam.CredentialReferenceID(route.CredentialID), CredentialGeneration: credentialGeneration,
		})
		if readErr != nil {
			useReadFailed = true
		} else if attempt != nil {
			ok := attempt.Outcome == string(seam.OutcomeCompleted)
			route.Evidence.LastReplyAt = timePointer(attempt.FinishedAt)
			route.Evidence.LastReplyOK = &ok
			signals = append(signals, readinessSignal{at: attempt.FinishedAt, ok: ok,
				cause: "The last provider reply did not complete.", routeGeneration: attempt.RouteGeneration,
				source: readinessFromReply, key: string(attempt.AttemptID) + ":" + attempt.Outcome})
		}
	}
	readinessLedgerFor(r.resources).number(route.ID, signals)
	latest, basis := latestReadinessSignal(signals)
	projection.OrderBasis = basis
	projection.ListingSeq = readinessSeqValue(signals, readinessFromListing)
	projection.ReplySeq = readinessSeqValue(signals, readinessFromReply)
	evidenceRouteGeneration := 0
	if latest != nil {
		evidenceRouteGeneration = latest.routeGeneration
	}
	projection.EvidenceRouteGeneration = evidenceRouteGeneration

	if !route.Enabled || route.Availability == "disabled" {
		setReadiness(route, seam.ProviderReadinessNotChecked, "")
		return projection
	}
	if route.Availability == "unavailable" {
		cause := route.UnavailableMessage
		if cause == "" {
			cause = "The provider route is unavailable."
		}
		setReadiness(route, seam.ProviderReadinessNeedsAttention, cause)
		return projection
	}
	if listingReadFailed || useReadFailed {
		cause := "Recent provider readiness evidence could not be read."
		if listingReadFailed && !useReadFailed {
			cause = "Model listing evidence could not be read."
		} else if useReadFailed && !listingReadFailed {
			cause = "Recent provider reply evidence could not be read."
		}
		setReadiness(route, seam.ProviderReadinessNeedsAttention, cause)
		return projection
	}
	if latest == nil {
		setReadiness(route, seam.ProviderReadinessNotChecked, "")
		return projection
	}
	if latest.ok {
		setReadiness(route, seam.ProviderReadinessReady, "")
		return projection
	}
	setReadiness(route, seam.ProviderReadinessNeedsAttention, latest.cause)
	return projection
}

// listingSignal reads modeldiscovery's own order: LatestAttempt is the
// newest listing record in its sequence (memory.go seq, route_store.go) and
// LastSuccess is that record or an older one, both already filtered to the
// current credential generation (route_evidence.go). So the latest attempt
// decides once it has an outcome; the last success stands while it runs.
func listingSignal(snapshot modeldiscovery.RouteEvidence) (*readinessSignal, *int) {
	if attempt := snapshot.LatestAttempt; attempt != nil {
		if attempt.FinishedAt != nil {
			cause := "The latest model listing did not succeed."
			if attempt.Cause == seam.CauseChatGPTSignInAgain {
				cause = seam.ChatGPTSignInAgainMessage
			}
			return &readinessSignal{at: *attempt.FinishedAt, ok: attempt.Outcome == modeldiscovery.Success,
				cause: cause, routeGeneration: attempt.Route.RouteGeneration,
				source: readinessFromListing, key: string(attempt.ID) + ":" + string(attempt.Outcome)}, &attempt.ModelCount
		}
		if attempt.Cause == "refresh_interrupted" && !snapshot.Refreshing {
			return &readinessSignal{at: attempt.StartedAt, cause: "The latest model listing was interrupted.",
				routeGeneration: attempt.Route.RouteGeneration, source: readinessFromListing,
				key: string(attempt.ID) + ":refresh_interrupted"}, nil
		}
	}
	if success := snapshot.LastSuccess; success != nil && success.FinishedAt != nil {
		count := success.ModelCount
		return &readinessSignal{at: *success.FinishedAt, ok: true, routeGeneration: success.Route.RouteGeneration,
			source: readinessFromListing, key: string(success.ID) + ":" + string(modeldiscovery.Success)}, &count
	}
	return nil, nil
}

func timePointer(value time.Time) *time.Time {
	value = value.UTC()
	return &value
}

func setReadiness(route *seam.ProviderTopologyRoute, readiness seam.ProviderReadiness, cause string) {
	route.Readiness, route.Cause = readiness, cause
}

func readinessCause(route *seam.ProviderTopologyRoute) string {
	if route.Cause != "" {
		return route.Cause
	}
	return "none"
}

func readinessLogValue[T any](value *T) any {
	if value == nil {
		return "not_observed"
	}
	return *value
}

func readinessOrderLogValue(value any) any {
	if value == nil {
		return "not_observed"
	}
	return value
}

func readinessOrderBasis(basis string) string {
	if basis == "" {
		return "not_projected"
	}
	return basis
}

func readinessRouteGenerationValue(value int) any {
	if value < 1 {
		return "not_observed"
	}
	return value
}

func readinessCredentialGenerationValue(value int64) any {
	if value < 1 {
		return "not_observed"
	}
	return value
}
