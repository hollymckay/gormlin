package heartbeatruntime

import (
	"context"
	"errors"

	"github.com/jeffpierce/gormlin/internal/config"
	"github.com/jeffpierce/gormlin/internal/seam"
)

// queueBlock is why a claimed run could not be queued yet; it is tried again.
type queueBlock struct {
	cause string
	err   error
	// gone is a conversation that was read and is missing or another agent's:
	// trying again cannot help unless the operator changes something.
	gone bool
}

// text is the saved cause: the code, then what was observed.
func (b *queueBlock) text() string {
	if b.err == nil {
		return b.cause
	}
	return boundCause(b.cause + ": " + b.err.Error())
}

// qualifyDue resolves the agent's current Main for one run and checks the agent.
// A schedule has no conversation of its own: every creator binds it to Main, so
// each run goes to Main as it is when the run is due.
func (s *Service) qualifyDue(ctx context.Context, schedule seam.HeartbeatSchedule, prepared *config.PreparedStandingAgent, prepareErr error) (seam.ConversationCoordinate, *queueBlock) {
	route, err := s.Conversations.ReadAgentRoute(ctx, schedule.StandingAgentID)
	if err != nil {
		return schedule.Destination, &queueBlock{cause: "destination_unavailable", err: err}
	}
	destination, err := s.Conversations.ReadConversationCoordinate(ctx, route.Target.ConversationID)
	if err != nil {
		typed, ok := asTyped(err)
		return schedule.Destination, &queueBlock{cause: "destination_unavailable", err: err, gone: ok && typed.Code == seam.CodeConversationMissing}
	}
	// Provider selection is deliberately not qualified against the schedule's
	// saved historical route. The common inbox resolves the live choice at send.
	if prepareErr != nil {
		return destination, &queueBlock{cause: "agent_unavailable", err: prepareErr}
	}
	definition, err := s.Configuration.VerifyPreparedStandingAgent(ctx, prepared)
	if err != nil {
		return destination, &queueBlock{cause: "agent_unavailable", err: err}
	}
	if definition != nil && !definition.Enabled {
		return destination, &queueBlock{cause: "agent_disabled"}
	}
	return destination, nil
}

func asTyped(err error) (seam.TypedError, bool) {
	var typed seam.TypedError
	if errors.As(err, &typed) {
		return typed, true
	}
	var pointer *seam.TypedError
	if errors.As(err, &pointer) && pointer != nil {
		return *pointer, true
	}
	return typed, false
}
