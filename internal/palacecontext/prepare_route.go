package palacecontext

import (
	"context"
	"errors"

	"github.com/jeffpierce/gormlin/internal/palacescope"
	"github.com/jeffpierce/gormlin/internal/seam"
)

var errProfileCaptureUnavailable = errors.New("bootstrap profile capture unavailable")

type bootstrapPreparer interface {
	PrepareBootstrap(context.Context, seam.PalaceBootstrapRequest, string, bool, string) (seam.PalaceBootstrapScope, func(context.Context) (seam.PalaceBootstrapResponse, error), error)
}

// prepareRoute pins one profile and revision for both bootstrap and whiff.
// A non-native service without capture can safely serve an explicit scope, but
// cannot establish coherent profile routing across two separate reads.
func (s *Service) prepareRoute(ctx context.Context, req seam.PalaceTurnContextRequest) (palacescope.WorkspaceBootstrapRoute, func(context.Context) (seam.PalaceBootstrapResponse, error), error) {
	route, err := palacescope.ResolveWorkspaceBootstrapUnresolved(req.WorkspaceRoot, seam.PalaceBootstrapRequest{}, req.Database)
	if err != nil {
		return route, nil, err
	}
	excluded := ""
	if req.PersonalDatabaseFailure != "" {
		excluded = req.Database
	}
	// Precedence, as for the bootstrap tool: a workspace .palace.toon route,
	// else the standing agent's profile, else the single-database fallback.
	if route.Status == "workspace_route" {
		s.logRouteSource(req, sourceWorkspace, route.Request.Profile, "", nil)
	} else if profile := palacescope.AgentProfileName(req.StandingAgentID); profile != "" {
		if r, prepared, ok := s.routeWithAgentProfile(ctx, req, excluded, profile); ok {
			return r, prepared, nil
		}
	} else {
		s.logRouteSource(req, sourceFallback, "", "", nil)
	}
	if !palacescope.BootstrapRequestHasRoute(route.Request) {
		return route, nil, nil
	}
	if preparer, ok := s.bootstrap.(bootstrapPreparer); ok {
		scope, prepared, err := preparer.PrepareBootstrap(ctx, route.Request, req.Database, false, excluded)
		if err != nil {
			route.Status, route.PersonalDatabase, route.ResolvedScope = "workspace_route_invalid", "", seam.PalaceBootstrapScope{}
			return route, nil, err
		}
		route.ResolvedScope, route.PersonalDatabase, route.ScopeResolved = scope, scope.Personal, true
		return route, prepared, nil
	}
	if route.Request.Profile != "" {
		route.Status, route.PersonalDatabase, route.ResolvedScope = "workspace_route_invalid", "", seam.PalaceBootstrapScope{}
		return route, nil, errProfileCaptureUnavailable
	}
	if excluded != "" && route.ResolvedScope.Personal == excluded {
		route.ResolvedScope.Personal, route.PersonalDatabase = "", ""
		route.Request.Scope = &route.ResolvedScope
	}
	return route, nil, nil
}
