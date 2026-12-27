package heartbeat

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"time"

	"github.com/jeffpierce/gormlin/internal/seam"
)

func dueAdvance(due, now time.Time, interval int64) time.Time {
	next := due.Add(time.Duration(interval) * time.Second)
	if next.After(now) {
		return next
	}
	missed := int64(now.Sub(next)/(time.Duration(interval)*time.Second)) + 1
	return next.Add(time.Duration(missed*interval) * time.Second)
}

// StableClaimCommandID and stableOccurrenceID name one due sequence of one
// schedule revision without encoding mutable clock state.
func StableClaimCommandID(scheduleID seam.OpaqueID, revision, dueSequence int64) seam.OpaqueID {
	return stableID("claim", scheduleID, revision, dueSequence)
}

func stableOccurrenceID(scheduleID seam.OpaqueID, revision, dueSequence int64) seam.OpaqueID {
	return stableID("occurrence", scheduleID, revision, dueSequence)
}

func stableID(kind string, scheduleID seam.OpaqueID, revision, sequence int64) seam.OpaqueID {
	sum := sha256.Sum256([]byte(kind + "\x00" + string(scheduleID) + "\x00" + fmt.Sprint(revision) + "\x00" + fmt.Sprint(sequence)))
	return seam.OpaqueID(hex.EncodeToString(sum[:16]))
}

// occurrenceOpen reports whether the schedule's latest occurrence still blocks
// the next due: it can still run (RunEnded).
func (s *Store) occurrenceOpen(principal, schedule string) bool {
	var latest *seam.HeartbeatOccurrence
	for _, o := range s.occurrences {
		if string(o.PrincipalID) == principal && string(o.ScheduleID) == schedule && (latest == nil || o.DueSequence > latest.DueSequence) {
			latest = o
		}
	}
	return latest != nil && !RunEnded(*latest)
}

func (s *Store) ClaimDue(_ context.Context, principal seam.OpaqueID, cmd seam.HeartbeatScheduleClaim) (out seam.HeartbeatClaimResult, err error) {
	if err = s.valid(); err != nil {
		return out, err
	}
	if !validID(principal) || !validID(cmd.CommandID) || !validID(cmd.ScheduleID) || cmd.Now.IsZero() || !validCoordinate(cmd.CurrentDestination, cmd.CurrentDestination.StandingAgentID) || !validSelection(cmd.CurrentBinding, cmd.CurrentRouteModel) || cmd.QualifiedConfigRevision == 0 {
		return out, errors.New("heartbeat: claim coordinates are invalid")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err = s.loadLocked(); err != nil {
		return out, err
	}
	schedule, err := s.scheduleLocked(string(principal), string(cmd.ScheduleID))
	if err != nil {
		return out, err
	}
	// The zero time is "not due" (a trigger schedule nothing has fired), never
	// "due long ago".
	if !schedule.Enabled || schedule.NextDueAt.IsZero() || schedule.NextDueAt.After(cmd.Now.UTC()) {
		return out, nil
	}
	if s.occurrenceOpen(string(principal), string(schedule.ScheduleID)) {
		s.log.Debug("heartbeat.claim_skipped_open_occurrence", "schedule_id", schedule.ScheduleID, "last_occurrence_id", schedule.LastOccurrenceID)
		return out, nil
	}
	// The run goes to the destination the scheduler resolved when it fell due
	// (the agent's Main); the schedule's saved destination is not compared.
	// Provider selection is resolved by the common inbox turn.
	now := time.Now().UTC()
	dueSequence := schedule.LastDueSequence + 1
	o := seam.HeartbeatOccurrence{SchemaVersion: seam.HeartbeatOccurrenceSchema, OccurrenceID: stableOccurrenceID(schedule.ScheduleID, schedule.Revision, dueSequence), PrincipalID: principal, ScheduleID: schedule.ScheduleID, ScheduleRevision: schedule.Revision, DueSequence: dueSequence, DueAt: schedule.NextDueAt, Destination: cmd.CurrentDestination, Binding: cmd.CurrentBinding, RouteModel: cmd.CurrentRouteModel, ExpectedConfigRevision: schedule.ExpectedConfigRevision, QualifiedConfigRevision: cmd.QualifiedConfigRevision, Prompt: schedule.Prompt, State: seam.HeartbeatOccurrencePending, CreatedAt: cmd.Now.UTC(), UpdatedAt: now}
	timing, err := NewTiming(schedule.IntervalSeconds, schedule.Cron, schedule.Trigger)
	if err != nil {
		return out, err
	}
	nextDue, err := timing.Advance(schedule.NextDueAt, cmd.Now)
	if err != nil {
		return out, fmt.Errorf("heartbeat: schedule %q next run: %w", schedule.ScheduleID, err)
	}
	previous := *schedule
	schedule.NextDueAt, schedule.LastClaimedAt = nextDue.UTC(), now
	schedule.LastDueSequence, schedule.LastOccurrenceID, schedule.LastHoldReason, schedule.UpdatedAt = o.DueSequence, o.OccurrenceID, o.HoldReason, now
	schedule.LastWakeOriginID, schedule.LastEnrollmentSequence, schedule.LastResolution = "", 0, ""
	stored := o
	s.occurrences[string(o.OccurrenceID)] = &stored
	s.noteEndLocked(schedule, &stored)
	if err = s.persistLocked(); err != nil {
		*schedule = previous
		delete(s.occurrences, string(o.OccurrenceID))
		return out, err
	}
	s.log.Info("heartbeat.occurrence_claimed", append([]any{"schedule_id", schedule.ScheduleID, "occurrence_id", o.OccurrenceID, "due_sequence", o.DueSequence, "due_at", o.DueAt, "state", string(o.State), "hold_reason", o.HoldReason, "next_due_at", schedule.NextDueAt, "last_claimed_at", schedule.LastClaimedAt}, timingFields(schedule)...)...)
	return seam.HeartbeatClaimResult{Claimed: true, Occurrence: &o}, nil
}
