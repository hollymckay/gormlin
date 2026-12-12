package main

import (
	"path/filepath"

	"github.com/jeffpierce/gormlin/internal/codexinstall"
	"github.com/jeffpierce/gormlin/internal/jobprocess"
	"github.com/jeffpierce/gormlin/internal/onboardingkey"
	"github.com/jeffpierce/gormlin/internal/providerhost"
	"github.com/jeffpierce/gormlin/internal/seam"
)

// wireNormalProviderAdmin connects the provider-facing Admin operations after
// the normal window's shared dependency projection has been assembled.
func (w *windowStartup) wireNormalProviderAdmin(d windowDeps, normal *windowNormal) {
	if w.providers == nil {
		return
	}
	normal.deps.CredentialDiscovery = providerhost.NewCredentialDiscovery(d.configAuthority, w.providers, w.log)
	normal.codexInstall = codexinstall.New(codexinstall.Options{
		Launcher:  jobprocess.NewWithOptions(w.log, jobprocess.Options{GuardLogPath: filepath.Join(d.cfg.DataRoot, "logs", "jobguard.log.jsonl")}),
		Discovery: normal.deps.CredentialDiscovery, Logger: w.log,
	})
	normal.deps.CodexInstall = normal.codexInstall
	normal.deps.SourceModels = providerhost.NewSourceModels(onboardingkey.ListProviderModels, nil, w.log,
		providerhost.WithClaudeSignInFile(d.configAuthority, w.providers.OAuthSessions),
		providerhost.WithCodexAppServer(w.providers),
		providerhost.WithRuntimeAccountModels(w.providers.Runtime),
		providerhost.WithRouteModelDiscovery(w.providers.ModelDiscovery),
		providerhost.WithEnrolledAccounts(d.configAuthority), modelRates(normal.pricing))
	normal.deps.ModelDiscovery = w.providers.ModelDiscovery
	normal.deps.PalaceEmbedders = providerhost.NewPalaceEmbedder(d.configAuthority, w.providers, w.log)
	// Claude installation retains consent; sign-in launches directly on operator action.
	claudeSetup := w.composeClaudeCodeSetup()
	normal.deps.ClaudeCodeInstall = claudeCodeInstallHandler(claudeSetup)
	normal.deps.ClaudeCodeSignIn = claudeCodeSignInHandler(claudeSetup)
	accountAdmin := providerhost.NewAccountAdmin(d.homes, d.configAuthority, w.providers, w.log)
	normal.deps.AccountAdmin = accountAdmin
	normal.deps.StateSources = append(normal.deps.StateSources, accountAdmin.(interface{ SetStateChangeSink(seam.StateChangeSink) }))
	normal.deps.AccountSignIn = accountAdmin.(seam.ProviderAccountSignInLauncher)
	enrollmentAdmin := providerhost.NewProviderRouteEnrollmentAdmin(d.homes, d.configAuthority, w.providers, w.log)
	normal.deps.RouteEnrollmentAdmin = enrollmentAdmin
}

// modelRates wires the Chat menu's prices to the pricing catalog; a host
// without pricing leaves the option unset rather than a typed-nil quoter.
func modelRates(prices *pricingHost) providerhost.SourceModelsOption {
	if prices == nil {
		return nil
	}
	return providerhost.WithModelRates(prices)
}
