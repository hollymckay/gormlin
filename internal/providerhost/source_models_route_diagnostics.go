package providerhost

import (
	"context"
	"errors"
	"log/slog"
	"regexp"

	"github.com/jeffpierce/gormlin/internal/modeldiscovery"
	"github.com/jeffpierce/gormlin/internal/providerconfig"
	"github.com/jeffpierce/gormlin/internal/seam"
)

// Preserve the coordinator's fixed cause at the decision point. A listing that
// overlaps other refresh work, or loses its runtime revision, is not evidence that
// the provider itself rejected the request. No provider body or error text is
// logged here. A failed listing degrades the model picker, so it is a WARN; the
// returned token becomes the reply's cause_detail.
func (c *SourceModelsCommand) logRouteDiscoveryFailure(request seam.SourceModelsRequest,
	route *SourceModelsAccountRoute, observed modeldiscovery.RouteObservation, err error) string {
	cause := "discovery_failed"
	var discoveryError *modeldiscovery.Error
	if errors.As(err, &discoveryError) && discoveryError.Cause != "" {
		cause = discoveryError.Cause
	} else if observed.Cause != "" {
		cause = observed.Cause
	}
	cause = causeToken(cause)
	level := slog.LevelWarn
	if observed.FinishedAt != nil && cause == observed.Cause &&
		(route.RouteTypeID == providerconfig.RouteTypeOllamaLocalProxy || route.RouteTypeID == providerconfig.RouteTypeOllamaSubscriptionLocalRelay) {
		// The inventory authority owns this route's availability transitions.
		level = slog.LevelDebug
	}
	c.log.Log(context.Background(), level, "source models route discovery unavailable", "effect", "the model picker has no fresh model list for this route", "module", "providerhost",
		"operation_id", string(request.CommandID), "account_id", route.AccountID,
		"route_instance_id", route.RouteInstanceID, "route_generation", route.RouteGeneration,
		"configuration_revision", route.ConfigRevision, "observation_id", observed.ID,
		"credential_generation", observed.CredentialGeneration, "cause", cause,
		"reply_cause_type", string(discoverySourceCause(cause)),
		"observation_id_present", observed.ID != "", "observation_finished", observed.FinishedAt != nil)
	return cause
}

// discoverySourceCause maps a fixed discovery cause onto the closed reply
// vocabulary. The exact token still travels as cause_detail.
func discoverySourceCause(cause string) seam.SourceModelsCause {
	switch cause {
	case "invalid_inventory":
		return seam.SourceModelsCauseInventoryInvalid
	case "route_credential_mismatch", "credential_expired", "credential_absent":
		return seam.SourceModelsCauseCredentialAbsent
	case "credential_rejected", "provider_http_401", "provider_http_403", seam.CauseChatGPTSignInAgain:
		return seam.SourceModelsCauseCredentialRejected
	case "discovery_unsupported":
		return seam.SourceModelsCauseUnsupported
	}
	return seam.SourceModelsCauseProviderUnavailable
}

var causeTokenPattern = regexp.MustCompile(`^[a-z0-9_]{1,64}$`)

// causeToken admits only a fixed lower-case token into the reply; anything
// else (free text, provider wording) becomes listing_failed.
func causeToken(value string) string {
	if causeTokenPattern.MatchString(value) {
		return value
	}
	return "listing_failed"
}
