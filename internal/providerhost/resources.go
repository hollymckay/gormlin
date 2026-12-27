// Package providerhost owns the shared provider capability graph. It does not
// publish configuration or admit messages; the caller owns those boundaries.
package providerhost

import (
	"context"
	"errors"
	"log/slog"
	"sync"

	"github.com/jeffpierce/gormlin/internal/config"
	"github.com/jeffpierce/gormlin/internal/credentialauthority"
	"github.com/jeffpierce/gormlin/internal/credentialsource"
	"github.com/jeffpierce/gormlin/internal/homes"
	"github.com/jeffpierce/gormlin/internal/modeldiscovery"
	"github.com/jeffpierce/gormlin/internal/provider/anthropic"
	"github.com/jeffpierce/gormlin/internal/provideractivation"
	"github.com/jeffpierce/gormlin/internal/providerconfig"
	"github.com/jeffpierce/gormlin/internal/providergeneration"
	"github.com/jeffpierce/gormlin/internal/providerruntime"
	"github.com/jeffpierce/gormlin/internal/seam"
	"github.com/jeffpierce/gormlin/internal/usage"
)

type Options struct {
	// Lifetime owns retained observers and operations. Open's context only
	// bounds construction. Nil preserves the caller's existing context contract.
	Lifetime        context.Context
	Homes           *homes.Homes
	Config          *config.Authority
	FingerprintKey  credentialauthority.FingerprintKeyProvider
	RequestCodec    anthropic.RequestCodec
	StreamCodec     anthropic.StreamCodec
	CodexExecutable string
	ManagedHomeRoot string
	// GuardLogPath is the job-guard log the host's crash-containment guard writes to.
	GuardLogPath      string
	BaseEnv           []string
	NativeEnvironment func() ([]string, error)
	ToolDefinitions   func() []seam.ToolDefinition
	Logger            *slog.Logger
	// Usage is the host's one usage store; it replays the usage log into its
	// own book, so the provider host must read the same instance as policy.
	Usage *usage.Store
}

type Resources struct {
	Credentials       *credentialauthority.Authority
	ProtectedMaterial *credentialauthority.ProtectedMaterialStore
	SIWC              *credentialauthority.SIWCStore
	OAuthSessions     *credentialauthority.OAuthBundleStore
	Runtime           *providerruntime.Registry
	Activation        *provideractivation.Authority
	ManagedRecovery   seam.ManagedRecoveryResolver
	ModelDiscovery    *modeldiscovery.Authority
	// CompatRates is attached to the pricing authority once the host has one.
	CompatRates       *CompatRateHub
	Usage             *usage.Store
	log               *slog.Logger
	config            *config.Authority
	native            *nativeResourceOwner
	recovery          *routeRecovery
	controlMu         sync.Mutex
	controlInstalled  bool
	operationsMu      sync.Mutex
	operations        *resourceOperations
	closeOnce         sync.Once
	closeMu           sync.Mutex
	closeErr          error
	closeDone         chan struct{}
	closeChanged      chan struct{}
	closeRetired      bool
	progress          shutdownProgress
	diagnosticMu      sync.Mutex
	nativeVersions    map[string]*nativeVersionObservation
	diagnosticSources CredentialSourcesDiagnostic
	codexLogins       *codexLoginRecords
}

func Open(ctx context.Context, options Options) (*Resources, error) {
	if ctx == nil || ctx.Err() != nil {
		return nil, resourceError("context_invalid")
	}
	lifetime := options.Lifetime
	if lifetime == nil {
		lifetime = ctx
	}
	if lifetime.Err() != nil {
		return nil, resourceError("lifetime_closed")
	}
	if options.Homes == nil || options.Config == nil || options.FingerprintKey == nil ||
		options.RequestCodec == nil || options.StreamCodec == nil || options.Usage == nil {
		return nil, resourceError("explicit_dependencies_required")
	}
	log := options.Logger
	if log == nil {
		log = slog.Default()
	}
	labels := accountLabels(options.Config)
	protectedMaterial := credentialauthority.NewProtectedMaterialStore(options.Homes)
	protectedMaterial.UseAccountLabels(labels)
	siwcStore := credentialauthority.NewSIWCStore(options.Homes)
	oauthSessions := credentialauthority.NewOAuthBundleStore(options.Homes, log)
	readEnvironment := options.NativeEnvironment
	if readEnvironment == nil {
		base := append([]string(nil), options.BaseEnv...)
		readEnvironment = func() ([]string, error) { return append([]string(nil), base...), nil }
	}
	codexLogins := openHostCodexLoginRecords(ctx, options.Config, log)
	credentials, err := credentialauthority.New(credentialauthority.Options{
		Homes: options.Homes, Logger: log, FingerprintKey: options.FingerprintKey,
		ConfigValidator: options.Config.ValidateCredentialMutation,
		Adapters: []credentialauthority.SourceAdapter{
			&credentialsource.SIWCObserver{Store: siwcStore},
			&credentialsource.AnthropicObserver{Logger: log, Sessions: oauthSessions, Labels: labels},
			&credentialsource.CodexObserver{Logger: log, RefreshImportedExecutable: newCodexExecutableRefresh(readEnvironment), Logins: codexLogins.asRecords()},
			&credentialsource.AnthropicEnvTokenObserver{Logger: log},
			&credentialsource.GeminiAPIKeyObserver{Logger: log},
			&credentialsource.AnthropicAPIKeyObserver{Logger: log},
			&credentialsource.OpenAIAPIKeyObserver{Logger: log},
			&credentialsource.OllamaCloudKeyObserver{Logger: log},
			&credentialsource.OllamaLocalPolicyObserver{Logger: log},
			&credentialsource.OllamaLocalAccountObserver{Logger: log},
			&credentialsource.ProtectedAPIKeyObserver{Logger: log, Reader: protectedMaterial, Provider: "openai", Route: providerconfig.RouteTypeOpenAIAPIHTTP, KindID: credentialsource.OpenAIProtectedAPIKeySource},
			&credentialsource.ProtectedAPIKeyObserver{Logger: log, Reader: protectedMaterial, Provider: "anthropic", Route: providerconfig.RouteTypeAnthropicAPIMessages, KindID: credentialsource.AnthropicProtectedAPIKeySource},
			&credentialsource.ProtectedAPIKeyObserver{Logger: log, Reader: protectedMaterial, Provider: "openai-compat", Route: providerconfig.RouteTypeOpenAICompatHTTP, KindID: credentialsource.OpenAICompatProtectedAPIKeySource},
			&credentialsource.ProtectedAPIKeyObserver{Logger: log, Reader: protectedMaterial, Provider: "gemini", Route: providerconfig.RouteTypeGeminiAPIGenerateContent, KindID: credentialsource.GeminiProtectedAPIKeySource},
			// The two providers added by the 2026-09-21 onboarding-api-key.v1
			// widening. Registering them here makes their protected material
			// resolvable by kind. Ollama's protected kind is selected by the
			// cloud route's blank-name default (enrollment_route.go); the
			// Anthropic subscription-token kind is selected explicitly: the
			// onboarding Activate path names
			// anthropic.subscription-protected-token.v1 via
			// ProviderEnrollment.CredentialSourceKind, and
			// enrollmentExplicitSourceFor resolves it on
			// RT-ANTHROPIC-SUBSCRIPTION-MESSAGES (see enrollment_route.go).
			&credentialsource.ProtectedAPIKeyObserver{Logger: log, Reader: protectedMaterial, Provider: "ollama", Route: providerconfig.RouteTypeOllamaSubscriptionCloudHTTP, KindID: credentialsource.OllamaProtectedAPIKeySource},
			&credentialsource.AnthropicSubscriptionProtectedTokenObserver{Logger: log, Reader: protectedMaterial},
		},
	})
	if err != nil {
		return nil, err
	}
	runtime := providerruntime.New(providerruntime.Options{Logger: log, RetireTimeout: runtimeRetireTimeout})
	gens := providergeneration.New(log)
	native := newNativeResourceOwner(options, credentials, log)
	resources := &Resources{
		SIWC:        siwcStore,
		Credentials: credentials, ProtectedMaterial: protectedMaterial, OAuthSessions: oauthSessions, Runtime: runtime,
		ManagedRecovery: native, native: native, Usage: options.Usage, log: log, config: options.Config,
		operations: newResourceOperations(lifetime), codexLogins: codexLogins,
	}
	factory, err := newRouteFactory(ctx, options, native, log)
	compatRates := &CompatRateHub{}
	if factory != nil {
		factory.compatRates = compatRates
	}
	if err != nil {
		return nil, resources.closeFailedOpen(err)
	}
	activation, err := provideractivation.New(provideractivation.Options{
		Config: options.Config, Homes: options.Homes, Runtime: runtime, Logger: log,
		Providers: &provideractivation.ProviderOptions{
			Credentials: credentials, Generations: gens, Factory: factory.Build,
			PlanConfig: func(ctx context.Context, snapshot config.Snapshot, command seam.ConfigApplyCommand) (provideractivation.ProviderCommand, error) {
				return buildNormalizedCommand(ctx, snapshot, credentials, command.CommandID, command.Source, command.Endpoint)
			},
		},
	})
	if err != nil {
		return nil, resources.closeFailedOpen(err)
	}
	resources.Activation = activation
	resources.ModelDiscovery = modeldiscovery.New(options.Homes, runtime, log)
	resources.CompatRates = compatRates
	resources.recovery = newRouteRecovery(lifetime, resources, options.Config, log)
	runtime.SetRouteRecovery(resources.recovery.recover)
	return resources, nil
}

func (r *Resources) NativeExecutable() string {
	if r == nil || r.native == nil {
		return ""
	}
	return r.native.NativeExecutable()
}

func (r *Resources) NativeExecutables() []string {
	if r == nil || r.native == nil {
		return nil
	}
	return r.native.executables()
}

func resourceError(cause string) error {
	return errors.New("providerhost: " + cause)
}
