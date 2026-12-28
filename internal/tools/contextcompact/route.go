package contextcompact

import (
	"context"

	"github.com/jeffpierce/gormlin/internal/palacescope"
	"github.com/jeffpierce/gormlin/internal/seam"
	"github.com/jeffpierce/gormlin/internal/tools"
)

// handoffScope names the databases one controlled handoff is saved to. The first
// of these that names both sessions and handoff decides, so the call works on a
// profile where nobody has configured the Palace:
//
//  1. what the caller names, over the work folder's .palace.toon;
//  2. the agent's own configured profile (palacescope.AgentProfileName);
//  3. the last completed handoff of this chat;
//  4. the agent's personal database, which the host creates before every turn.
//
// A role that 1 leaves open is saved in the personal database. refusal says what
// could not be read when err is not nil.
func handoffScope(ctx context.Context, cfg Config, execution tools.ExecutionContext, conversation seam.OpaqueID, p params) (scope seam.PalaceBootstrapScope, refusal string, err error) {
	explicit := p.Scope
	if explicit != nil && *explicit == (seam.PalaceBootstrapScope{}) {
		explicit = nil // a model that fills in every optional field names nothing
	}
	resolve := func(request seam.PalaceBootstrapRequest) (palacescope.WorkspaceBootstrapRoute, error) {
		return palacescope.ResolveWorkspaceBootstrap(ctx, execution.WorkspaceRoot, cfg.Bootstrap, request, execution.ExplicitPersonalPalaceDatabase)
	}
	route, err := resolve(seam.PalaceBootstrapRequest{Profile: p.Profile, Scope: cloneScope(explicit)})
	if err != nil {
		return scope, "workspace Palace routing could not be resolved; no rollover was submitted", err
	}
	scope = route.ResolvedScope
	if route.Status == "no_workspace_route" && explicit == nil {
		if profile := palacescope.AgentProfileName(execution.StandingAgentID); profile != "" {
			named, err := resolve(seam.PalaceBootstrapRequest{Profile: profile})
			if err != nil && !palacescope.ProfileHasNoRoute(err) {
				return scope, "the agent's Palace profile could not be resolved; no rollover was submitted", err
			}
			if err == nil && named.ResolvedScope.Sessions != "" && named.ResolvedScope.Handoff != "" {
				return named.ResolvedScope, "", nil
			}
		}
		if reader, ok := cfg.Store.(interface {
			ReadHandoffRoute(context.Context, seam.OpaqueID) (string, string, error)
		}); ok {
			sessions, handoff, err := reader.ReadHandoffRoute(ctx, conversation)
			if err != nil {
				return scope, "could not read this conversation's last handoff route", err
			}
			if sessions != "" && handoff != "" {
				scope.Sessions, scope.Handoff = sessions, handoff
			}
		}
	}
	if scope.Sessions == "" {
		scope.Sessions = execution.PersonalPalaceDatabase
	}
	if scope.Handoff == "" {
		scope.Handoff = execution.PersonalPalaceDatabase
	}
	return scope, "", nil
}
