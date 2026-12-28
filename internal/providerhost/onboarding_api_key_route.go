package providerhost

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"syscall"

	"github.com/jeffpierce/gormlin/internal/config"
	"github.com/jeffpierce/gormlin/internal/credentialauthority"
	"github.com/jeffpierce/gormlin/internal/homes"
	"github.com/jeffpierce/gormlin/internal/providerconfig"
	"github.com/jeffpierce/gormlin/internal/seam"
)

var apiKeyRejected = errors.New("provider rejected the selected key")

// NewAPIKeyConnector shares the canonical route enroller and sole material owner.
func NewAPIKeyConnector(db *homes.Homes, authority *config.Authority, resources *Resources, endpoint seam.SurfaceEndpoint, log *slog.Logger) seam.APIKeyConnector {
	admin := NewProviderRouteEnrollmentAdmin(db, authority, resources, log).(*EnrollmentAdmin)
	connect := func(ctx context.Context, request seam.APIKeyConnectRequest, secret []byte, list seam.APIKeyModelLister) (seam.APIKeyConnectReply, error) {
		route, ok := apiKeyRoute(request.Provider)
		base, baseOK := apiKeyBase(route)
		kind := apiKeyEnrollmentSourceKind(request.Provider)
		out := seam.APIKeyConnectReply{SchemaVersion: seam.OnboardingAPIKeySchema, CommandID: request.CommandID, AccountID: request.AccountID, BillingLaneID: request.BillingLaneID, RouteInstanceID: request.RouteInstanceID, CredentialReferenceID: request.CredentialReferenceID, CredentialSourceID: request.CredentialSourceID, Provider: request.Provider, RouteTypeID: route, Models: []seam.ProviderModel{}, Status: "failed"}
		var routeSettings json.RawMessage
		if (request.Compat != nil) != (request.Provider == seam.APIKeyProviderOpenAICompat) {
			return out, apiKeyRefusal(seam.CodeProtocolUnqualified, "compat_registration_mismatch", seam.RefusalTargetNotFound)
		}
		if request.Provider == seam.APIKeyProviderOpenAICompat {
			settings, err := compatConnectSettings(request.Compat)
			if err != nil {
				_, cause := enrollmentFailureCategory(err)
				attrs := []any{"module", "providerhost", "receipt", true, "command_id", request.CommandID, "account_id", request.AccountID, "cause", cause}
				if request.Compat != nil {
					attrs = append(attrs, "host_kind", request.Compat.HostKind, "price_source", request.Compat.PriceSource,
						"host_class", providerconfig.CompatHostClass(request.Compat.BaseURL))
				}
				admin.log.Info("openai-compat connect refused", attrs...)
				return out, err
			}
			base, baseOK, routeSettings = settings.BaseURL, true, compatSettingsJSON(settings)
			list = compatConnectList(settings, secret, admin.log, request.CommandID)
			admin.log.Info("openai-compat connect admitted", "module", "providerhost", "receipt", true, "command_id", request.CommandID,
				"account_id", request.AccountID, "display_name", settings.DisplayName, "host_kind", settings.HostKind,
				"price_source", settings.PriceSource, "dialect", compatdialectSummary(settings.Dialect))
		}
		if !ok || !baseOK || !protectedSourceWired(route, kind) {
			return out, apiKeyRefusal(seam.CodeProtocolUnqualified, "api_key_provider_unregistered", seam.RefusalTargetNotFound)
		}
		if err := admin.refuseDuplicateAPIKey(ctx, request.Provider, route, request.CredentialSourceID, request.AccountID, request.CommandID, secret, base); err != nil {
			return out, err
		}
		enrollment := seam.ProviderRouteEnrollment{CommandID: request.CommandID, RouteTypeID: route, ExecutionMode: seam.ExecutionModeOrdinary, AccountID: request.AccountID, AccountLabel: request.AccountLabel, AccountPurpose: request.AccountPurpose, BillingLaneID: request.BillingLaneID, BillingLaneLabel: request.BillingLaneLabel, RouteInstanceID: request.RouteInstanceID, RouteLabel: request.RouteLabel, CredentialSourceID: request.CredentialSourceID, CredentialSourceKind: kind, CredentialReferenceID: request.CredentialReferenceID, BaseURL: base, RouteSettings: routeSettings}
		inventory := seam.APIKeyInventory{Models: []seam.ProviderModel{}, Cause: "inventory_not_observed"}
		before := func(op context.Context) (*credentialauthority.PreparedMaterial, error) {
			if resources == nil || resources.ProtectedMaterial == nil {
				return nil, apiKeyRefusal(seam.CodeCredentialUnavailable, "api_key_material_store_unavailable", seam.RefusalCredentialUnavailable)
			}
			admin.log.Info("api key connect preparing exact selected source", "module", "providerhost", "command_id", request.CommandID, "account_id", request.AccountID, "route_instance_id", request.RouteInstanceID, "credential_source_id", request.CredentialSourceID)
			candidate, err := resources.ProtectedMaterial.PrepareAPIKey(op, request.CredentialSourceID, request.AccountID, string(request.Provider), route, secret, true)
			if err != nil {
				if op.Err() != nil {
					return nil, op.Err()
				}
				cause := "api_key_material_store_unavailable"
				var material *credentialauthority.MaterialEnrollmentError
				if errors.As(err, &material) {
					cause = material.Cause
				}
				var errno syscall.Errno
				errors.As(err, &errno)
				admin.log.Error("api key material effect failed", "effect", "the key was not stored; the connect is refused", "module", "providerhost", "command_id", request.CommandID,
					"cause", cause, "errno", int(errno))
				return nil, &apiKeyMaterialFailure{apiKeyRefusal(seam.CodeCredentialUnavailable, cause, seam.RefusalCredentialUnavailable), err}
			}
			accepted := false
			defer func() {
				if !accepted {
					candidate.Discard()
				}
			}()
			if list != nil {
				var err error
				inventory, err = list(op)
				if err != nil {
					return nil, err
				}
			}
			if inventory.AuthRejected {
				return nil, apiKeyRejected
			}
			accepted = true
			return candidate, nil
		}
		receipt, err := admin.enrollProviderRoute(ctx, enrollment, endpoint, before)
		if err != nil {
			code, cause := enrollmentFailureCategory(err)
			if errors.Is(err, apiKeyRejected) {
				cause = inventory.Cause
				out.Cause = cause
				admin.log.Info("api key connect failed", "module", "providerhost", "command_id", request.CommandID, "provider", request.Provider, "cause", cause)
				return out, nil
			}
			admin.log.Warn("api key connect failed", "effect", "the provider was not connected; the operator is told the cause", "module", "providerhost", "command_id", request.CommandID, "provider", request.Provider, "cause", cause, "error_code", code)
			return out, err
		}
		out.Status = "connected"
		out.ReceiptID = receipt.ReceiptID
		out.ResultingRevision = receipt.ResultingRevision
		out.Models = append(out.Models, inventory.Models...)
		out.InventoryObserved = inventory.Observed
		out.Cause = inventory.Cause
		admin.log.Info("api key connected", "module", "providerhost", "command_id", request.CommandID, "provider", request.Provider, "account_id", request.AccountID, "route_instance_id", request.RouteInstanceID, "inventory_observed", inventory.Observed, "model_count", len(inventory.Models))
		return out, nil
	}
	calls := &commandCalls[seam.APIKeyConnectReply]{}
	connectOnce := func(ctx context.Context, request seam.APIKeyConnectRequest, secret []byte, list seam.APIKeyModelLister) (seam.APIKeyConnectReply, error) {
		return calls.do(request.CommandID, func() (seam.APIKeyConnectReply, error) { return connect(ctx, request, secret, list) })
	}
	return seam.APIKeyConnector{Connect: connectOnce, Track: func(id seam.OpaqueID) (context.Context, func()) { return admin.TrackConnection(id, endpoint) }, Cancel: func(ctx context.Context, id seam.OpaqueID) (seam.ConnectionCancelReply, error) {
		return admin.CancelConnection(ctx, id, endpoint)
	}, Close: admin.cancelConnections}

}

// Safe protocol cause and original driver/OS cause remain available independently.
type apiKeyMaterialFailure struct {
	typed error
	err   error
}

func (e *apiKeyMaterialFailure) Error() string   { return e.typed.Error() }
func (e *apiKeyMaterialFailure) Unwrap() []error { return []error{e.typed, e.err} }
