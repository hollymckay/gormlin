package palacecontext

import (
	"context"
	"errors"
	"sync"

	"github.com/jeffpierce/gormlin/internal/palacescope"
	"github.com/jeffpierce/gormlin/internal/seam"
)

// Routing sources, logged once per turn-one context build.
const (
	sourceWorkspace    = "workspace"
	sourceAgentProfile = "agent_profile"
	sourceFallback     = "fallback"
)

// routeWithAgentProfile resolves the six-role scope from the standing agent's
// profile when no workspace .palace.toon routes this turn. ok=false means the
// caller keeps its single-database route; a failure never fails the turn.
func (s *Service) routeWithAgentProfile(ctx context.Context, req seam.PalaceTurnContextRequest, excluded, profile string) (palacescope.WorkspaceBootstrapRoute, func(context.Context) (seam.PalaceBootstrapResponse, error), bool) {
	route, err := palacescope.ResolveWorkspaceBootstrapUnresolved(req.WorkspaceRoot, seam.PalaceBootstrapRequest{Profile: profile}, req.Database)
	if err != nil {
		s.logRouteSource(req, sourceFallback, profile, "profile_request_invalid", err)
		return route, nil, false
	}
	preparer, ok := s.bootstrap.(bootstrapPreparer)
	if !ok {
		s.logRouteSource(req, sourceFallback, profile, "profile_capture_unavailable", errProfileCaptureUnavailable)
		return route, nil, false
	}
	// Automatic context keeps the historical single-personal-database fallback
	// when an agent name has no configured profile. The richer personal/about
	// fallback belongs only to an explicit palace_bootstrap tool call.
	scope, prepared, err := preparer.PrepareBootstrap(ctx, route.Request, req.Database, false, excluded)
	if err != nil {
		var typed seam.TypedError
		cause := "profile_resolve_failed"
		if errors.As(err, &typed) && typed.UnderlyingCause.Type != "" {
			cause = typed.UnderlyingCause.Type
		}
		s.logRouteSource(req, sourceFallback, profile, cause, err)
		return route, nil, false
	}
	route.Status, route.ResolvedScope, route.PersonalDatabase, route.ScopeResolved = sourceAgentProfile, scope, scope.Personal, true
	s.logRouteSource(req, sourceAgentProfile, profile, "", nil)
	return route, prepared, true
}

// unconfiguredProfiles remembers, per process, the agent/profile pairs already
// reported as having no configured bootstrap profile.
var unconfiguredProfiles sync.Map

// logRouteSource records the chosen scope source. Turn-one builds log at INFO;
// later turns and estimates re-resolve the same route and log at DEBUG.
//
// An agent whose profile is simply not configured (bootstrap_unknown_profile)
// is a normal setup, not a fault: the single-database fallback is the intended
// behavior and nobody can act on it mid-run. It logs INFO once per agent and
// profile per process, then DEBUG (gormlin_bugs:201: every worker's first turn
// used to add a WARN to Diagnostics). Any other profile failure is a real
// fault and stays WARN on the turn-one build.
func (s *Service) logRouteSource(req seam.PalaceTurnContextRequest, source, profile, cause string, err error) {
	args := []any{"module", "palace", "decision_point", "palace_context_route", "conversation_id", req.ConversationID,
		"standing_agent_id", req.StandingAgentID, "source", source, "profile", profile, "personal_database", req.Database, "bootstrap_turn", req.Bootstrap}
	if err != nil {
		args = append(args, "cause_type", cause, "error", err.Error(), "effect", "automatic context uses the single-database fallback this turn")
		if cause == "bootstrap_unknown_profile" {
			if _, seen := unconfiguredProfiles.LoadOrStore(string(req.StandingAgentID)+"\x00"+profile, true); !seen {
				s.log.Info("palace automatic context: agent has no configured profile", append(args, "repeat", "later turns of this agent log at DEBUG")...)
			} else {
				s.log.Debug("palace automatic context: agent has no configured profile", args...)
			}
			return
		}
		if req.Bootstrap {
			s.log.Warn("palace automatic context: agent profile unusable", args...)
		} else {
			s.log.Debug("palace automatic context: agent profile unusable", args...)
		}
		return
	}
	if req.Bootstrap {
		s.log.Info("palace automatic context: scope source chosen", args...)
	} else {
		s.log.Debug("palace automatic context: scope source chosen", args...)
	}
}
