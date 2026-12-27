package heartbeatruntime

import (
	"context"

	"github.com/jeffpierce/gormlin/internal/seam"
)

// currentMain is the agent's Main conversation as it is now. A schedule's saved
// destination is only what it was created with; no decision reads it.
func (s *Service) currentMain(ctx context.Context, agent seam.OpaqueID) (seam.ConversationCoordinate, error) {
	route, err := s.Conversations.ReadAgentRoute(ctx, agent)
	if err != nil {
		return seam.ConversationCoordinate{}, err
	}
	return s.Conversations.ReadConversationCoordinate(ctx, route.Target.ConversationID)
}

// withMain shows a schedule with the conversation its runs go to now. When Main
// cannot be read the saved destination stays, and the log says why.
func (s *Service) withMain(ctx context.Context, schedule seam.HeartbeatSchedule) seam.HeartbeatSchedule {
	main, err := s.currentMain(ctx, schedule.StandingAgentID)
	if err != nil {
		s.Logger.Warn("heartbeat.main_unreadable", "module", "heartbeat", "schedule_id", schedule.ScheduleID, "cause", err.Error(), "effect", "the saved conversation is shown")
		return schedule
	}
	schedule.Destination = main
	return schedule
}
