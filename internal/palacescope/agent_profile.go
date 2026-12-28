package palacescope

import (
	"errors"
	"strings"

	"github.com/jeffpierce/gormlin/internal/seam"
)

// AgentProfileName maps a standing agent to the Palace bootstrap profile it
// uses: the agent's short name ("agent:prime:main" -> "prime"). The agent
// definition carries no profile field, so the name is the whole mapping. An
// id of any other shape (e.g. a hashed "agent_<sha>") names no profile.
func AgentProfileName(agent seam.OpaqueID) string {
	parts := strings.Split(string(agent), ":")
	if len(parts) < 2 || parts[0] != "agent" {
		return ""
	}
	return strings.TrimSpace(parts[1])
}

// ProfileHasNoRoute reports that resolving a profile failed because it is not
// configured or names no databases, not because it could not be read.
func ProfileHasNoRoute(err error) bool {
	var typed seam.TypedError
	if !errors.As(err, &typed) {
		return false
	}
	switch typed.UnderlyingCause.Type {
	case "bootstrap_unknown_profile", "bootstrap_routing_required", seam.PalaceProfileRoleRoutingUnresolved:
		return true
	}
	return false
}
