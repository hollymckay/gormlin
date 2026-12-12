package bridge

import (
	"github.com/jeffpierce/gormlin/internal/seam"
	"log/slog"
)

func (r *Router) routeForOnboarding(schema string) routeHandler {
	switch schema {
	case seam.OnboardingLocalModelsSchema:
		return r.routeOnboardingLocal
	case seam.OnboardingAPIKeySchema:
		// The one route with its own parameter list; adapted here so the table
		// stays one shape and the route keeps its explicit dependencies.
		return func(env Envelope, deps Deps, log *slog.Logger) {
			r.RouteOnboardingAPIKey(env, deps.OnboardingAPIKey, deps.Endpoint, deps.Lanes, log)
		}
	case seam.CredentialDiscoverySchema:
		return r.routeCredentialDiscovery
	case seam.CompatPresetsSchema:
		return r.routeCompatPresets
	case seam.PalaceEmbeddersSchema:
		return r.routePalaceEmbedders
	case seam.CodexInstallSchema:
		return r.routeCodexInstallOwned
	case seam.SourceModelsSchema:
		return r.routeSourceModels
	case SchemaNativeFilePick:
		return r.routeNativeFilePick
	// Installation retains explicit consent. Sign-in launches directly from the
	// operator command; the host resolves the installed executable at use.
	case SchemaClaudeCodeInstall:
		return r.routeClaudeCodeInstall
	case SchemaClaudeCodeSignIn:
		return r.routeClaudeCodeSignIn
	case seam.OnboardingWorkspaceSchema:
		return r.routeOnboardingWorkspace
	}
	return nil
}
