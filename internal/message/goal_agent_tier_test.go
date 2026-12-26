package message

import (
	"context"

	"github.com/jeffpierce/gormlin/internal/seam"
)

type sameTarget struct{}

func (sameTarget) ResolveGoalTarget(_ context.Context, principal, standing seam.OpaqueID, original seam.ConversationCoordinate) (seam.GoalTarget, error) {
	return seam.GoalTarget{PrincipalID: principal, StandingAgentID: standing, Original: original, Current: original,
		SuccessorLinks: []seam.GoalTargetSuccessor{}, ChainState: "original"}, nil
}
