package contextcompact

import (
	"context"
	"encoding/json"

	"github.com/jeffpierce/gormlin/internal/palacescope"
	"github.com/jeffpierce/gormlin/internal/seam"
	"github.com/jeffpierce/gormlin/internal/tools"
)

// handoffScope names the databases one controlled handoff is saved to. The first
// of these that supplies both sessions and handoff decides, so the call works on
// a profile where nobody has configured the Palace:
//
//  1. what the caller names, over the work folder's .palace.toon;
//  2. the agent's own configured profile (palacescope.AgentProfileName), unless
//     the caller named a profile;
//  3. the last completed handoff of this chat;
//  4. the agent's personal database, which the host creates before every turn.
//
// A sessions or handoff database the caller names is used whatever source fills
// in the other. refusal says what could not be read when err is not nil.
func handoffScope(ctx context.Context, cfg Config, execution tools.ExecutionContext, conversation seam.OpaqueID, p params) (scope seam.PalaceBootstrapScope, refusal string, err error) {
	var named seam.PalaceBootstrapScope
	if p.Scope != nil {
		named = *p.Scope
	}
	resolve := func(request seam.PalaceBootstrapRequest) (palacescope.WorkspaceBootstrapRoute, error) {
		return palacescope.ResolveWorkspaceBootstrap(ctx, execution.WorkspaceRoot, cfg.Bootstrap, request, execution.ExplicitPersonalPalaceDatabase)
	}
	route, err := resolve(seam.PalaceBootstrapRequest{Profile: p.Profile, Scope: &named})
	if err != nil {
		return scope, "workspace Palace routing could not be resolved; no rollover was submitted", err
	}
	scope = route.ResolvedScope
	if both(scope) {
		return scope, "", nil
	}
	// save fills in the pair of a later source; the roles found so far stay.
	save := func(sessions, handoff string) (seam.PalaceBootstrapScope, string, error) {
		scope.Sessions, scope.Handoff = sessions, handoff
		if named.Sessions != "" {
			scope.Sessions = named.Sessions
		}
		if named.Handoff != "" {
			scope.Handoff = named.Handoff
		}
		return scope, "", nil
	}
	if profile := palacescope.AgentProfileName(execution.StandingAgentID); profile != "" && p.Profile == "" {
		own, err := resolve(seam.PalaceBootstrapRequest{Profile: profile})
		if err != nil && !palacescope.ProfileHasNoRoute(err) {
			return scope, "the agent's Palace profile could not be resolved; no rollover was submitted", err
		}
		if err == nil && both(own.ResolvedScope) {
			return save(own.ResolvedScope.Sessions, own.ResolvedScope.Handoff)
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
			return save(sessions, handoff)
		}
	}
	return save(execution.PersonalPalaceDatabase, execution.PersonalPalaceDatabase)
}

func both(scope seam.PalaceBootstrapScope) bool { return scope.Sessions != "" && scope.Handoff != "" }

// withoutRoute drops the profile and scope of a call the host ordered, unread:
// the host decides where that handoff goes. Arguments that are not one JSON
// object are returned as they are; decode refuses them.
func withoutRoute(raw []byte) []byte {
	var fields map[string]json.RawMessage
	if json.Unmarshal(raw, &fields) != nil || fields == nil {
		return raw
	}
	delete(fields, "profile")
	delete(fields, "scope")
	kept, err := json.Marshal(fields)
	if err != nil {
		return raw
	}
	return kept
}
