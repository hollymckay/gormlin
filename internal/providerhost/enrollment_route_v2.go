package providerhost

import (
	"context"
	"time"

	"github.com/jeffpierce/gormlin/internal/config"
	"github.com/jeffpierce/gormlin/internal/credentialauthority"
	"github.com/jeffpierce/gormlin/internal/credentialsource"
	"github.com/jeffpierce/gormlin/internal/provideractivation"
	"github.com/jeffpierce/gormlin/internal/providerconfig"
	"github.com/jeffpierce/gormlin/internal/seam"
)

func (a *EnrollmentAdmin) EnrollProviderRoute(ctx context.Context, request seam.ProviderRouteEnrollment, endpoint seam.SurfaceEndpoint) (seam.ProviderRouteEnrollmentReply, error) {
	if ctx == nil || a == nil {
		return seam.ProviderRouteEnrollmentReply{}, enrollmentError(seam.CodeRouteUnavailable, "enrollment_admin_unavailable")
	}
	return a.enrollments.do(request.CommandID, func() (seam.ProviderRouteEnrollmentReply, error) {
		operation, finish := a.TrackConnection(request.CommandID, endpoint)
		defer finish()
		ctx, stop := connectionContext(ctx, operation)
		defer stop()
		return a.enrollProviderRoute(ctx, request, endpoint, nil)
	})
}

// before runs only after exact intent replay/commit resolution, before publication.
func (a *EnrollmentAdmin) enrollProviderRoute(ctx context.Context, request seam.ProviderRouteEnrollment, endpoint seam.SurfaceEndpoint, before func(context.Context) (*credentialauthority.PreparedMaterial, error)) (seam.ProviderRouteEnrollmentReply, error) {
	var out seam.ProviderRouteEnrollmentReply
	if ctx == nil || a == nil || a.db == nil || a.config == nil || a.resources == nil || a.resources.Activation == nil || a.resources.Runtime == nil || a.resources.Credentials == nil {
		return out, enrollmentError(seam.CodeRouteUnavailable, "enrollment_admin_unavailable")
	}
	ctx, finish, operationErr := a.resources.beginPreparation(ctx)
	if operationErr != nil {
		return out, operationErr
	}
	defer finish()
	if request.ExecutionMode == "" {
		request.ExecutionMode = seam.ExecutionModeOrdinary
	}
	if err := ValidateProviderRouteEnrollment(request); err != nil {
		return out, err
	}
	// The person signs in before the gate is taken: a sign-in has no time limit, and
	// one left open in the browser must not hold every other connection. The request is
	// checked first, so one that cannot be applied never replaces a saved session; it is
	// checked again below against the settings as they are after the sign-in.
	if id, _ := canonicalEnrollmentRouteID(request.RouteTypeID); id == providerconfig.RouteTypeOpenAISubscriptionResponses {
		beforeSignIn, err := a.config.Read(ctx)
		if err != nil {
			return out, err
		}
		if _, err := a.prepareRouteEnrollmentCommand(ctx, beforeSignIn, request, endpoint); err != nil {
			return out, err
		}
		if err := a.resources.signInChatGPT(ctx, request.CredentialSourceID); err != nil {
			return out, err
		}
	}
	select {
	case a.gate <- struct{}{}:
		defer func() { <-a.gate }()
	case <-ctx.Done():
		return out, ctx.Err()
	}
	snapshot, readErr := a.config.Read(ctx)
	if readErr != nil {
		return out, readErr
	}
	if err := verifyClaudeOAuthEnrollmentSource(ctx, snapshot, request); err != nil {
		return out, err
	}
	command, err := a.prepareRouteEnrollmentCommand(ctx, snapshot, request, endpoint)
	if err != nil {
		return out, err
	}
	command = a.withRouteEnrollmentDelta(command, request, endpoint)
	started := time.Now()
	prepared := false
	var material *credentialauthority.PreparedMaterial
	defer func() {
		if material != nil {
			material.Discard()
		}
	}()
	delay := 25 * time.Millisecond
	for {
		if before != nil && !prepared {
			if material, err = before(ctx); err != nil {
				return out, err
			}
			prepared = true
		}
		command = command.WithMaterial(material)
		// Settings that change meanwhile never refuse this: the activation
		// coordinator re-applies the enrollment delta to the live settings, and
		// the prepared sign-in material is carried into that rebuilt command.
		receipt, applyErr := a.resources.Activation.ApplyProviders(ctx, command)
		if applyErr != nil {
			code, cause := enrollmentFailureCategory(applyErr)
			if cause == "provider_runtime_not_ready" {
				a.log.Info("provider route enrollment observing current publication", "module", "config", "command_id", request.CommandID, "route_id", request.RouteInstanceID, "cause", cause, "retry_ms", delay.Milliseconds())
				select {
				case <-ctx.Done():
					return out, ctx.Err()
				case <-time.After(delay):
				}
				if delay < time.Second {
					delay *= 2
				}
				continue
			}
			a.log.Warn("provider route enrollment activation unconfirmed", "effect", "the enrollment may or may not have been applied; the operator is told it is unconfirmed", "module", "config", "command_id", request.CommandID, "route_id", request.RouteInstanceID, "cause", cause, "error_code", code, "elapsed_ms", time.Since(started).Milliseconds())
			return out, applyErr
		}
		a.log.InfoContext(ctx, "provider.models.invalidated", "module", string(seam.ModuleModelDiscovery),
			"operation_id", string(request.CommandID), "cause", "account_added", "account_id", request.AccountID,
			"route_count", 1, "models_removed", 0, "models_added", 0, "config_revision", receipt.ResultingRevision,
			"inventory_count_complete", false, "inventory_count_cause", "new_route_inventory_not_observed")
		topology, readErr := NewAdminReader(a.config, a.resources).ReadProviderTopology(ctx)
		if readErr != nil {
			return out, readErr
		}
		return seam.ProviderRouteEnrollmentReply{SchemaVersion: seam.ProviderRouteEnrollmentSchema, CommandID: request.CommandID, ReceiptID: receipt.ReceiptID, ResultingRevision: receipt.ResultingRevision, AccountID: request.AccountID, RouteInstanceID: request.RouteInstanceID, CredentialReferenceID: request.CredentialReferenceID, Topology: topology}, nil
	}
}

// verifyClaudeOAuthEnrollmentSource rechecks the configured OAuth record
// before creating a durable subscription-route intent. Discovery is a useful
// candidate observation, but it can become stale before the operator continues.
// A readable OAuth-shaped record still makes no authentication or billing claim.
func verifyClaudeOAuthEnrollmentSource(ctx context.Context, snapshot config.Snapshot, request seam.ProviderRouteEnrollment) error {
	legacy := routeEnrollmentLegacy(request)
	route, ok := enrollmentRouteForRequest(legacy)
	if !ok || route.descriptor.ID != providerconfig.RouteTypeAnthropicSubscriptionMessages ||
		!route.fileSource || route.sourceKind != credentialsource.AnthropicVendorObserver {
		return nil
	}
	found, _, err := credentialsource.ClaudeOAuthSignInPresence(ctx, snapshot.Config.ClaudeCredentialsPath)
	if err != nil {
		return enrollmentError(seam.CodeCredentialUnavailable, "claude_oauth_source_unavailable")
	}
	if !found {
		return enrollmentError(seam.CodeCredentialUnavailable, "claude_oauth_sign_in_not_found")
	}
	return nil
}

func routeEnrollmentLegacy(r seam.ProviderRouteEnrollment) seam.ProviderEnrollment {
	return seam.ProviderEnrollment{CommandID: r.CommandID, RouteTypeID: r.RouteTypeID, ExecutionMode: r.ExecutionMode, NativeExecutable: r.NativeExecutable, NativeInstallationPath: r.NativeInstallationPath,
		AccountID: r.AccountID, AccountLabel: r.AccountLabel, AccountPurpose: r.AccountPurpose, BillingLaneID: r.BillingLaneID, BillingLaneLabel: r.BillingLaneLabel,
		RouteInstanceID: r.RouteInstanceID, RouteLabel: r.RouteLabel, CredentialSourceID: r.CredentialSourceID, CredentialSourceKind: r.CredentialSourceKind,
		CredentialReferenceID: r.CredentialReferenceID, BaseURL: r.BaseURL, EnvironmentName: r.EnvironmentName, LocalOnly: r.LocalOnly, RouteSettings: r.RouteSettings}
}

func (a *EnrollmentAdmin) prepareRouteEnrollmentCommand(ctx context.Context, snapshot config.Snapshot, request seam.ProviderRouteEnrollment, endpoint seam.SurfaceEndpoint) (provideractivation.ProviderCommand, error) {
	legacy := routeEnrollmentLegacy(request)
	routeInfo, ok := enrollmentRouteForRequest(legacy)
	if !ok {
		return provideractivation.ProviderCommand{}, enrollmentError(seam.CodeProtocolUnqualified, "enrollment_route_invalid")
	}
	desired := snapshot.Config.Providers.Desired.DeepCopy()
	if err := checkEnrollmentIDs(ctx, desired, legacy, joinsOllamaAccount(desired, routeInfo, legacy)); err != nil {
		return provideractivation.ProviderCommand{}, err
	}
	installation, executable, err := a.enrollmentNativeInstallation(ctx, routeInfo, legacy)
	if err != nil {
		return provideractivation.ProviderCommand{}, err
	}
	if err := appendRouteEnrollmentEntities(&desired, routeInfo, legacy, executable, installation); err != nil {
		return provideractivation.ProviderCommand{}, err
	}
	command, err := buildNormalizedCommand(ctx, snapshot, a.resources.Credentials, request.CommandID, "gui", &endpoint)
	if err != nil {
		return provideractivation.ProviderCommand{}, enrollmentError(seam.CodeRouteUnavailable, "enrollment_historical_plan_unavailable")
	}
	if command.RouteGrantRevisions == nil {
		command.RouteGrantRevisions = make(map[string]map[seam.ExecutionMode]int64)
	}
	command.Config.Desired = desired
	locator, err := a.enrollmentSourceLocator(ctx, snapshot, routeInfo, request)
	if err != nil {
		return provideractivation.ProviderCommand{}, err
	}
	plan, err := enrollmentActivationPlan(desired, routeInfo, legacy, request.CommandID, locator)
	if err != nil {
		return provideractivation.ProviderCommand{}, err
	}
	command.Credentials = append(command.Credentials, plan)

	command.RouteGrantRevisions[request.RouteInstanceID] = map[seam.ExecutionMode]int64{request.ExecutionMode: 1}
	generations := map[string]int{}
	for id, generation := range snapshot.Config.Providers.RouteGenerations {
		generations[id] = generation
	}
	generations[request.RouteInstanceID] = 1
	if !desired.ValidateStructure(providerconfig.DefaultRegistry()).Valid() {
		return provideractivation.ProviderCommand{}, enrollmentError(seam.CodeConfigInvalid, "enrollment_candidate_invalid")
	}
	if _, _, err := config.ValidateProviderState(config.ProviderState{Desired: desired, RouteGenerations: generations}, providerconfig.DefaultRegistry()); err != nil {
		return provideractivation.ProviderCommand{}, enrollmentError(seam.CodeConfigInvalid, "enrollment_candidate_invalid")
	}
	return command, nil
}
