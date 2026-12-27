package heartbeatruntime

import (
	"context"
	"errors"

	"github.com/jeffpierce/gormlin/internal/seam"
)

func (s *Service) Prepare(ctx context.Context, endpoint seam.SurfaceEndpoint, agent seam.OpaqueID) (Prepared, error) {
	var out Prepared
	if s == nil || s.Homes == nil || s.Configuration == nil || s.Conversations == nil || endpoint.PrincipalID == "" || agent == "" {
		return out, errors.New("heartbeat: preparation authority is unavailable")
	}
	snapshot, err := s.Configuration.Read(ctx)
	if err != nil {
		return out, err
	}
	prepared, err := s.Configuration.PrepareStandingAgent(ctx, snapshot.Revision, agent)
	if err != nil {
		return out, err
	}
	revision := snapshot.Revision
	definition, err := s.Configuration.VerifyPreparedStandingAgent(ctx, prepared)
	if err != nil {
		return out, err
	}
	if definition != nil && definition.StandingAgentID != agent {
		return out, errors.New("heartbeat: prepared standing agent does not match requested agent")
	}
	if definition != nil && !definition.Enabled {
		return out, errors.New("heartbeat: standing agent is disabled")
	}
	coordinate, err := s.currentMain(ctx, agent)
	if err != nil {
		return out, err
	}
	return Prepared{Destination: coordinate, ConfigRevision: revision}, nil
}

// PrepareExisting re-qualifies a saved schedule against the agent's current Main.
func (s *Service) PrepareExisting(ctx context.Context, endpoint seam.SurfaceEndpoint, scheduleID seam.OpaqueID) (Prepared, error) {
	var out Prepared
	schedule, err := s.Store.Read(ctx, endpoint.PrincipalID, scheduleID)
	if err != nil {
		return out, err
	}
	snapshot, err := s.Configuration.Read(ctx)
	if err != nil {
		return out, err
	}
	prepared, err := s.Configuration.PrepareStandingAgent(ctx, snapshot.Revision, schedule.StandingAgentID)
	if err != nil {
		return out, err
	}
	current, err := s.currentMain(ctx, schedule.StandingAgentID)
	if err != nil {
		return out, err
	}
	revision := snapshot.Revision
	definition, err := s.Configuration.VerifyPreparedStandingAgent(ctx, prepared)
	if err != nil || (definition != nil && !definition.Enabled) {
		if err == nil {
			err = errors.New("heartbeat: standing agent is disabled")
		}
		return out, err
	}
	if definition != nil && definition.StandingAgentID != schedule.StandingAgentID {
		return out, errors.New("heartbeat: prepared standing agent does not match saved schedule")
	}
	return Prepared{Destination: current, Binding: schedule.Binding, RouteModel: schedule.RouteModel, ConfigRevision: revision}, nil
}
