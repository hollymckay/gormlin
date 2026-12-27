package heartbeatruntime

import (
	"context"

	"github.com/jeffpierce/gormlin/internal/seam"
)

func (s *Service) Update(ctx context.Context, endpoint seam.SurfaceEndpoint, cmd seam.HeartbeatScheduleUpdate) (seam.HeartbeatSchedule, error) {
	// The saved schedule owns the target: an update carries settings only, so
	// the request can neither move the schedule to another agent nor rewrite the
	// conversation it runs in. Read the saved item for its agent and for the
	// revision it was last qualified at; the store merges under its own lock.
	saved, err := s.Store.Read(ctx, endpoint.PrincipalID, cmd.ScheduleID)
	if err != nil {
		s.logScheduleItem(seam.ConfigItemEdit, cmd.CommandID, cmd.ScheduleID, 0, 0, itemOutcome(err), err)
		return seam.HeartbeatSchedule{}, err
	}
	revision := saved.ExpectedConfigRevision
	if pauseOnly(cmd) {
		// A pause only disables the schedule, so there is no setting to qualify
		// and it must still work while the saved Palace definition is held.
		s.Logger.Info("heartbeat.update_pause_skips_qualification", "module", "heartbeat", "receipt", true, "schedule_id", cmd.ScheduleID, "agent_id", saved.StandingAgentID,
			"cause", "a pause-only update keeps the saved qualification")
	} else {
		// Qualify the saved agent against the conversation its Main is now, not
		// the destination the schedule was created with (main_destination.go).
		// A held definition refuses the save and leaves the schedule as it was.
		snapshot, prepared, _, e := s.scheduleChoice(ctx, saved.StandingAgentID, nil)
		if e == nil {
			var main seam.ConversationCoordinate
			if main, e = s.currentMain(ctx, saved.StandingAgentID); e == nil {
				e = s.qualifyTarget(ctx, prepared, saved.StandingAgentID, main)
			}
		}
		if e != nil {
			s.Logger.Info("heartbeat.update_refused", "module", "heartbeat", "receipt", true, "schedule_id", cmd.ScheduleID, "agent_id", saved.StandingAgentID, "cause", e.Error())
			return seam.HeartbeatSchedule{}, e
		}
		revision = snapshot.Revision
	}
	updated, err := s.Store.Update(ctx, endpoint.PrincipalID, cmd, revision)
	s.logScheduleItem(seam.ConfigItemEdit, cmd.CommandID, cmd.ScheduleID, saved.Revision, updated.Revision, itemOutcome(err), err)
	if err != nil {
		return updated, err
	}
	return s.returned(s.withMain(ctx, updated), nil)
}

// pauseOnly reports whether the command asks for nothing but a pause: an
// explicit disable with no setting to save. That one shape skips qualification;
// any command carrying a setting, a resume included, is qualified first.
func pauseOnly(cmd seam.HeartbeatScheduleUpdate) bool {
	return cmd.Enabled != nil && !*cmd.Enabled && cmd.Prompt == nil && cmd.IntervalSeconds == nil && cmd.Cron == nil && cmd.Trigger == nil
}

// Delete removes one schedule by id. A schedule already gone is a success:
// the operator's intent (no such schedule) already holds.
func (s *Service) Delete(ctx context.Context, endpoint seam.SurfaceEndpoint, cmd seam.HeartbeatScheduleDelete) error {
	err := s.Store.Delete(ctx, endpoint.PrincipalID, cmd)
	if scheduleMissing(err) {
		s.logScheduleItem(seam.ConfigItemRemove, cmd.CommandID, cmd.ScheduleID, 0, 0, "already_removed", nil)
		return nil
	}
	s.logScheduleItem(seam.ConfigItemRemove, cmd.CommandID, cmd.ScheduleID, 0, 0, itemOutcome(err), err)
	return err
}

func (s *Service) PauseAll(ctx context.Context, endpoint seam.SurfaceEndpoint) (seam.HeartbeatBulkResult, error) {
	return s.Store.PauseAll(ctx, endpoint.PrincipalID)
}

func (s *Service) ResumeAll(ctx context.Context, endpoint seam.SurfaceEndpoint) (seam.HeartbeatBulkResult, error) {
	return s.Store.ResumeAll(ctx, endpoint.PrincipalID)
}

func (s *Service) List(ctx context.Context, endpoint seam.SurfaceEndpoint, cursor string, limit int) (seam.HeartbeatSchedulePage, error) {
	page, err := s.Store.List(ctx, endpoint.PrincipalID, cursor, limit)
	if err != nil {
		return page, err
	}
	for i := range page.Schedules {
		page.Schedules[i] = s.withListening(s.withMain(ctx, page.Schedules[i]))
	}
	return page, nil
}

func (s *Service) Read(ctx context.Context, endpoint seam.SurfaceEndpoint, scheduleID seam.OpaqueID) (seam.HeartbeatSchedule, error) {
	schedule, err := s.Store.Read(ctx, endpoint.PrincipalID, scheduleID)
	if err != nil {
		return schedule, err
	}
	return s.withListening(s.withMain(ctx, schedule)), nil
}

func (s *Service) Occurrences(ctx context.Context, endpoint seam.SurfaceEndpoint, scheduleID seam.OpaqueID, cursor string, limit int) (seam.HeartbeatOccurrencePage, error) {
	page, err := s.Store.ListOccurrences(ctx, endpoint.PrincipalID, scheduleID, cursor, limit)
	if err != nil {
		return seam.HeartbeatOccurrencePage{}, err
	}
	for i := range page.Occurrences {
		occurrence := page.Occurrences[i]
		if occurrence.Resolution == "" || occurrence.Resolution == seam.HeartbeatResolutionInterrupted || occurrence.State == seam.HeartbeatOccurrenceHeld {
			occurrence.Execution = s.observeOccurrenceExecution(ctx, occurrence)
		}
		page.Occurrences[i] = occurrence
	}
	return page, nil
}

var _ seam.HeartbeatControl = (*Service)(nil)
