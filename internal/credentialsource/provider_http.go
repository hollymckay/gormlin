package credentialsource

import (
	"context"
	"errors"
	"log/slog"
	"net/url"
	"os"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/jeffpierce/gormlin/internal/credentialauthority"
	"github.com/jeffpierce/gormlin/internal/seam"
)

const (
	GeminiAPIKeySource      = credentialauthority.KindGeminiEnvironmentKey
	AnthropicAPIKeySource   = credentialauthority.KindAnthropicEnvironmentKey
	OpenAIAPIKeySource      = credentialauthority.KindOpenAIEnvironmentKey
	OllamaCloudKeySource    = credentialauthority.KindOllamaEnvironmentKey
	OllamaLocalPolicySource = "ollama.local-endpoint-policy.v1"
	providerKeyMaxBytes     = 128 * 1024
)

// GeminiAPIKeyObserver reads one explicitly named environment variable. It
// never searches ambient provider locations or refreshes a credential.
type GeminiAPIKeyObserver struct{ Logger *slog.Logger }

func (*GeminiAPIKeyObserver) Kind() string { return GeminiAPIKeySource }
func (o *GeminiAPIKeyObserver) Resolve(ctx context.Context, source credentialauthority.SourceRecord) (credentialauthority.ObservedCredential, error) {
	return resolveProviderKey(ctx, source, GeminiAPIKeySource, providerGemini, oLogger(o))
}

// AnthropicAPIKeyObserver reads one explicitly named environment variable for
// the metered Anthropic Messages route. It is a separate account and payer lane
// from any Claude subscription source and never borrows that source's material.
type AnthropicAPIKeyObserver struct{ Logger *slog.Logger }

func (*AnthropicAPIKeyObserver) Kind() string { return AnthropicAPIKeySource }
func (o *AnthropicAPIKeyObserver) Resolve(ctx context.Context, source credentialauthority.SourceRecord) (credentialauthority.ObservedCredential, error) {
	return resolveProviderKey(ctx, source, AnthropicAPIKeySource, providerAnthropicAPI, oLogger(o))
}

// OpenAIAPIKeyObserver reads one explicitly named environment variable for the
// metered OpenAI HTTP route. It is unrelated to the Codex subscription source.
type OpenAIAPIKeyObserver struct{ Logger *slog.Logger }

func (*OpenAIAPIKeyObserver) Kind() string { return OpenAIAPIKeySource }
func (o *OpenAIAPIKeyObserver) Resolve(ctx context.Context, source credentialauthority.SourceRecord) (credentialauthority.ObservedCredential, error) {
	return resolveProviderKey(ctx, source, OpenAIAPIKeySource, providerOpenAIAPI, oLogger(o))
}

// OllamaCloudKeyObserver reads one explicitly named environment variable for
// the Ollama cloud route. Cloud billing/account identity is owned elsewhere.
type OllamaCloudKeyObserver struct{ Logger *slog.Logger }

func (*OllamaCloudKeyObserver) Kind() string { return OllamaCloudKeySource }
func (o *OllamaCloudKeyObserver) Resolve(ctx context.Context, source credentialauthority.SourceRecord) (credentialauthority.ObservedCredential, error) {
	return resolveProviderKey(ctx, source, OllamaCloudKeySource, providerOllamaCloud, oLogger(o))
}

// OllamaLocalPolicyObserver proves only an explicitly configured loopback
// endpoint policy. It holds no secret and never adds an authorization header.
type OllamaLocalPolicyObserver struct{ Logger *slog.Logger }

func (*OllamaLocalPolicyObserver) Kind() string { return OllamaLocalPolicySource }
func (o *OllamaLocalPolicyObserver) Resolve(ctx context.Context, source credentialauthority.SourceRecord) (credentialauthority.ObservedCredential, error) {
	fail := func(reason string) (credentialauthority.ObservedCredential, error) {
		logProviderHold(oLogger(o), source, OllamaLocalPolicySource, reason)
		return credentialauthority.ObservedCredential{}, providerHTTPFailure(reason)
	}
	if reason := observationEnded(ctx); reason != "" {
		return fail(reason)
	}
	if !validProviderSource(source, OllamaLocalPolicySource) ||
		source.Locator.Kind != "endpoint" || source.Locator.EnvName != "" {
		return fail("explicit_observer_source_required")
	}
	endpoint, ok := localEndpoint(source.Locator.Path)
	if !ok {
		return fail("endpoint_policy_unavailable")
	}
	if reason := observationEnded(ctx); reason != "" {
		return fail(reason)
	}
	handle := &providerHTTPHandle{provider: providerOllamaLocal, authClass: seam.AuthClassLocalPolicy, endpoint: endpoint}
	logProviderObserved(oLogger(o), source, OllamaLocalPolicySource)
	return credentialauthority.ObservedCredential{
		Handle: handle, EffectiveAuthClass: seam.AuthClassLocalPolicy,
		Outcome: seam.CredentialResolved, StableIdentity: true,
		PrivateFingerprintInput: []byte("local-endpoint-policy|" + endpoint),
		MutationOwner:           credentialauthority.OwnershipVendorObserver,
	}, nil
}

type providerKind uint8

const (
	providerGemini providerKind = iota + 1
	providerOllamaCloud
	providerOllamaLocal
	providerOpenAIAPI
	providerAnthropicAPI
	providerOpenAICompat
)

func resolveProviderKey(ctx context.Context, source credentialauthority.SourceRecord, kind string, provider providerKind, logger *slog.Logger) (credentialauthority.ObservedCredential, error) {
	fail := func(reason string) (credentialauthority.ObservedCredential, error) {
		logProviderHold(logger, source, kind, reason)
		return credentialauthority.ObservedCredential{}, providerHTTPFailure(reason)
	}
	if reason := observationEnded(ctx); reason != "" {
		return fail(reason)
	}
	if !validProviderSource(source, kind) || source.Locator.Kind != "environment" ||
		source.Locator.Path != "" || !validEnvName(source.Locator.EnvName) {
		return fail("explicit_observer_source_required")
	}
	if reason := observationEnded(ctx); reason != "" {
		return fail(reason)
	}
	value, present := os.LookupEnv(source.Locator.EnvName)
	if !present || !validProviderSecret(value) {
		return fail("credential_unavailable")
	}
	if reason := observationEnded(ctx); reason != "" {
		return fail(reason)
	}
	// Qualification proves only that the explicitly selected source is
	// available now. Keep the handle name-bound so each request observes its
	// current value and rotation; never retain the value in the observation.
	handle := &providerHTTPHandle{provider: provider, authClass: seam.AuthClassAPIKey, envName: source.Locator.EnvName}
	logProviderObserved(logger, source, kind)
	return credentialauthority.ObservedCredential{
		Handle: handle, EffectiveAuthClass: seam.AuthClassAPIKey,
		Outcome: seam.CredentialResolved, StableIdentity: true,
		MutationOwner: credentialauthority.OwnershipVendorObserver,
	}, nil
}

func validProviderSource(source credentialauthority.SourceRecord, kind string) bool {
	return source.Kind == kind && source.Ownership == credentialauthority.OwnershipVendorObserver &&
		source.Enabled && source.SourceID != "" && source.AccountID != "" && source.Revision > 0
}

func validEnvName(name string) bool {
	return name != "" && len(name) <= 256 && utf8.ValidString(name) &&
		!strings.Contains(name, "=") && strings.IndexFunc(name, unicode.IsControl) < 0
}

func validProviderSecret(value string) bool {
	return value != "" && strings.TrimSpace(value) != "" && len(value) <= providerKeyMaxBytes && utf8.ValidString(value) &&
		strings.IndexFunc(value, unicode.IsControl) < 0
}

func localEndpoint(raw string) (string, bool) {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "http" || u.User != nil || u.Opaque != "" ||
		u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || (u.Path != "" && u.Path != "/") ||
		!isLoopbackHost(u.Hostname()) || u.Host == "" || !validEndpointPort(u) {
		return "", false
	}
	u.Path, u.RawPath = "", ""
	return strings.TrimRight(u.String(), "/"), true
}

func isLoopbackHost(host string) bool {
	return strings.EqualFold(host, "localhost") || host == "127.0.0.1" || host == "::1"
}

func validEndpointPort(u *url.URL) bool {
	if strings.HasSuffix(u.Host, ":") {
		return false
	}
	port := u.Port()
	if port == "" {
		return true
	}
	number, err := strconv.Atoi(port)
	return err == nil && number > 0 && number <= 65535
}

func oLogger(value interface{ getLogger() *slog.Logger }) *slog.Logger { return value.getLogger() }

func (o *GeminiAPIKeyObserver) getLogger() *slog.Logger {
	if o == nil {
		return nil
	}
	return o.Logger
}
func (o *AnthropicAPIKeyObserver) getLogger() *slog.Logger {
	if o == nil {
		return nil
	}
	return o.Logger
}
func (o *OpenAIAPIKeyObserver) getLogger() *slog.Logger {
	if o == nil {
		return nil
	}
	return o.Logger
}
func (o *OllamaCloudKeyObserver) getLogger() *slog.Logger {
	if o == nil {
		return nil
	}
	return o.Logger
}
func (o *OllamaLocalPolicyObserver) getLogger() *slog.Logger {
	if o == nil {
		return nil
	}
	return o.Logger
}

func logProviderHold(logger *slog.Logger, source credentialauthority.SourceRecord, kind, reason string) {
	if logger != nil {
		logger.Info("credential source observation held", "module", "credential", "receipt", true,
			"source_id", source.SourceID, "account_id", source.AccountID, "source_revision", source.Revision,
			"source_kind", kind, "cause_type", reason)
	}
}

func logProviderObserved(logger *slog.Logger, source credentialauthority.SourceRecord, kind string) {
	if logger != nil {
		logger.Debug("credential source observed", "module", "credential", "source_id", source.SourceID,
			"account_id", source.AccountID, "source_revision", source.Revision, "source_kind", kind,
			"mutation_owner", credentialauthority.OwnershipVendorObserver)
	}
}

// observationEnded names why ctx ended before an observation finished, as
// the held receipt's cause_type: deadline_exceeded when its deadline passed
// (a timeout is a timeout), source_observation_cancelled when the caller
// cancelled it or gave none; empty while it is live.
func observationEnded(ctx context.Context) string {
	switch {
	case ctx == nil:
		return "source_observation_cancelled"
	case ctx.Err() == nil:
		return ""
	case errors.Is(ctx.Err(), context.DeadlineExceeded):
		return "deadline_exceeded"
	}
	return "source_observation_cancelled"
}

func providerHTTPFailure(reason string) error {
	message := "The selected provider credential source could not be observed. No provider request was made."
	if reason == "credential_unavailable" {
		message = "The selected credential is unavailable. Set the explicitly configured environment variable, then retry."
	}
	if reason == "siwc_sign_in_again" {
		message = "ChatGPT ended this account's sign-in. Sign in again: Admin > Providers, this account, Continue with ChatGPT. Its chats and settings stay."
	}
	return seam.TypedError{Code: seam.CodeCredentialUnavailable, Phase: seam.PhaseCredential,
		Retryability: seam.RetryExplicitPolicyOnly, Fallback: seam.FallbackNever,
		Resumption: seam.ResumptionManual, Presentation: seam.PresentationOperatorAttention,
		Message: message, UnderlyingCause: seam.UnderlyingCause{Source: "credentialsource.provider-http", Type: reason}}
}

var _ credentialauthority.SourceAdapter = (*GeminiAPIKeyObserver)(nil)
var _ credentialauthority.SourceAdapter = (*AnthropicAPIKeyObserver)(nil)
var _ credentialauthority.SourceAdapter = (*OpenAIAPIKeyObserver)(nil)
var _ credentialauthority.SourceAdapter = (*OllamaCloudKeyObserver)(nil)
var _ credentialauthority.SourceAdapter = (*OllamaLocalPolicyObserver)(nil)
