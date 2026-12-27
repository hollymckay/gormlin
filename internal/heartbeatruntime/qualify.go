package heartbeatruntime

import (
	"context"
	"errors"
	"fmt"
	"log/slog"

	"github.com/jeffpierce/gormlin/internal/config"
	"github.com/jeffpierce/gormlin/internal/conversation"
	"github.com/jeffpierce/gormlin/internal/heartbeat"
	"github.com/jeffpierce/gormlin/internal/homes"
	"github.com/jeffpierce/gormlin/internal/seam"
)

// Config is the host-owned authority set used by the scheduler. No provider
// client or page supplied URL belongs here.
type Config struct {
	Homes         *homes.Homes
	Store         *heartbeat.Store
	Conversations *conversation.Store
	Activity      seam.AgentActivityReader
	Configuration *config.Authority
	Endpoint      seam.SurfaceEndpoint
	Lifetime      context.Context
	Logger        *slog.Logger
	// WorkChanges is raised when conversation work moves (an inbox item or a
	// turn's result). The scheduler reads an enrolled wake's result then.
	WorkChanges <-chan struct{}
	// Subscriptions is the MCP client's account of one wanted resource
	// subscription, read when a trigger schedule is returned to a caller. Nil,
	// or false, leaves the schedule's Listening absent.
	Subscriptions func(server, uri string) (seam.MCPResourceSubscriptionState, bool)
	// ResourceWants hands the MCP client the (server, uri) set the enabled
	// trigger schedules want (triggers.go). Nil turns the trigger join off.
	ResourceWants func([]seam.MCPResourceWant)
	// TabWants hands the browser wiring the (url, selector) set the enabled
	// browser_tab trigger schedules want watched (triggers.go). Nil turns the
	// tab trigger join off.
	TabWants func([]seam.BrowserTabWant)
}

type Prepared = seam.HeartbeatPrepared

// currentRevision is the live configuration revision, read from the
// configuration authority.
func (s *Service) currentRevision(ctx context.Context) (uint64, error) {
	snapshot, err := s.Configuration.Read(ctx)
	if err != nil {
		return 0, err
	}
	if snapshot.Revision == 0 {
		return 0, errors.New("heartbeat: active configuration revision is missing")
	}
	return snapshot.Revision, nil
}

func (s *Service) qualifyTarget(ctx context.Context, prepared *config.PreparedStandingAgent, agent seam.OpaqueID, destination seam.ConversationCoordinate) error {
	if destination.StandingAgentID != agent {
		return errors.New("heartbeat: destination agent does not match schedule agent")
	}
	// A schedule targets a conversation, not one head of it: every turn moves
	// the head, so the conversation only has to exist and belong to the agent.
	current, err := s.Conversations.ReadConversationCoordinate(ctx, destination.ConversationID)
	if err != nil {
		return err
	}
	if current.StandingAgentID != agent {
		return errors.New("heartbeat: destination conversation belongs to another agent")
	}
	// Saved schedule route coordinates are retained as provenance only. The
	// inbox turn resolves the current conversation choice when it is dispatched.
	definition, err := s.Configuration.VerifyPreparedStandingAgent(ctx, prepared)
	if err != nil {
		return err
	}
	if definition != nil && definition.StandingAgentID != agent {
		return errors.New("heartbeat: prepared standing agent does not match schedule agent")
	}
	if definition != nil && !definition.Enabled {
		return errors.New("heartbeat: standing agent is disabled")
	}
	return nil
}

func (s *Service) qualifySchedule(ctx context.Context, prepared *config.PreparedStandingAgent, agent seam.OpaqueID, destination seam.ConversationCoordinate) error {
	if err := s.qualifyTarget(ctx, prepared, agent, destination); err != nil {
		return err
	}
	route, err := s.Conversations.ReadAgentRoute(ctx, agent)
	if err != nil {
		return fmt.Errorf("heartbeat: standing agent route is unavailable: %w", err)
	}
	if route.Target.ConversationID != destination.ConversationID {
		return errors.New("heartbeat: standing agent route does not own destination")
	}
	return nil
}
