// Package credentialsource contains explicit, account-scoped source adapters.
// Preparation qualifies explicit sources. Credential reads and authorized refresh
// occur at use, never as a side effect of diagnostic construction.
package credentialsource

import (
	"context"
	"log/slog"
	"path/filepath"
	"time"

	"github.com/jeffpierce/gormlin/internal/credentialauthority"
	"github.com/jeffpierce/gormlin/internal/seam"
)

// AnthropicVendorObserver aliases the authority's spelling of this source kind.
// The authority owns the fencing policy for it (ruling B, 2026-09-21; see
// internal/credentialauthority/trusted_local_source.go), so the constant is
// declared there and this package has no second spelling of it.
const AnthropicVendorObserver = credentialauthority.KindAnthropicVendorObserver

type AnthropicObserver struct {
	Logger   *slog.Logger
	Now      func() time.Time
	Sessions OAuthSessionOwner
	// Labels names an account in the sentence a sign-in that has ended puts on the page.
	Labels credentialauthority.AccountLabels
}

func (a *AnthropicObserver) Kind() string { return AnthropicVendorObserver }

// Resolve qualifies the explicitly enrolled sign-in file source and returns a
// handle bound to its exact path. It reads no token here: ruling B makes the
// local Claude credentials file trusted, so the token is resolved inside the
// caller's own request frame at each use (anthropic_handle.go), exactly as the
// earlier implementation's authManager.BearerToken does.
//
// Three consequences of that, all deliberate:
//
//   - The identity handed to the authority is the SOURCE's identity - account,
//     opaque source id, exact absolute path - and never the file body or a token
//     (anthropic_source_identity.go). Rotation therefore leaves the fingerprint
//     unchanged, keeps the same generation, and needs no requalification.
//   - ExpiresAt is left unset. An expiry captured here would be a claim about a
//     token this credential does not keep, and the authority would later fence a
//     route on it.
//   - A missing, unreadable or expired file is not a failure of this observation
//     and never holds startup. It surfaces at use, on this provider's routes
//     only, as credential_absent / credential_rejected. Preparation logs only
//     source metadata; it does not inspect or refresh the sign-in.
func (a *AnthropicObserver) Resolve(ctx context.Context, source credentialauthority.SourceRecord) (credentialauthority.ObservedCredential, error) {
	if ctx == nil || ctx.Err() != nil {
		return a.fail(source, "source_observation_cancelled")
	}
	if source.Kind != a.Kind() || source.Ownership != credentialauthority.OwnershipVendorObserver ||
		!source.Enabled || source.SourceID == "" || source.AccountID == "" || source.Revision <= 0 ||
		source.Locator.Kind != "file" || !filepath.IsAbs(source.Locator.Path) || source.Locator.EnvName != "" {
		return a.fail(source, "explicit_observer_source_required")
	}
	handle := &anthropicObserverHandle{path: source.Locator.Path, sourceID: source.SourceID,
		accountID: source.AccountID, now: a.Now, logger: a.Logger, sessions: a.Sessions, labels: a.Labels}
	identity := anthropicSourceIdentityInput(source)
	if a.Logger != nil {
		a.Logger.Debug("credential source observed", "module", "credential", "source_id", source.SourceID,
			"account_id", source.AccountID, "source_revision", source.Revision, "source_kind", a.Kind(),
			"mutation_owner", credentialauthority.OwnershipVendorObserver,
			"file_state", "not_read_at_preparation",
			"resolution", "at_use", "identity_projection", anthropicSourceIdentityProjection,
			"identity_input_bytes", len(identity))
	}
	return credentialauthority.ObservedCredential{Handle: handle,
		EffectiveAuthClass: seam.AuthClassSubscriptionOAuth, Outcome: seam.CredentialResolved,
		PrivateFingerprintInput: identity, StableIdentity: true,
		MutationOwner: credentialauthority.OwnershipVendorObserver}, nil
}

func (a *AnthropicObserver) fail(source credentialauthority.SourceRecord, reason string) (credentialauthority.ObservedCredential, error) {
	if a != nil && a.Logger != nil {
		a.Logger.Info("credential source observation held", "module", "credential", "receipt", true,
			"source_id", source.SourceID, "account_id", source.AccountID, "source_revision", source.Revision,
			"source_kind", AnthropicVendorObserver, "cause_type", reason)
	}
	return credentialauthority.ObservedCredential{}, observerFailure(reason)
}

func observerFailure(reason string) error {
	message := "The selected credential source could not be observed. No refresh or provider request was made."
	if reason == "vendor_refresh_required" {
		message = "Refresh the selected account through its owning vendor application, then retry. Gormlin did not change its credentials."
	}
	return seam.TypedError{Code: seam.CodeCredentialUnavailable, Phase: seam.PhaseCredential,
		Retryability: seam.RetryExplicitPolicyOnly, Fallback: seam.FallbackNever,
		Resumption: seam.ResumptionManual, Presentation: seam.PresentationOperatorAttention,
		Message: message, UnderlyingCause: seam.UnderlyingCause{Source: "credentialsource.anthropic", Type: reason}}
}

var _ credentialauthority.SourceAdapter = (*AnthropicObserver)(nil)
