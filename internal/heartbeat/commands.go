package heartbeat

import (
	"context"
	"errors"
	"reflect"
	"time"

	"github.com/jeffpierce/gormlin/internal/seam"
)

// Create saves a new schedule. configRevision is the live configuration revision the
// caller qualified it against (heartbeatruntime stamps it; no caller supplies it), saved as
// the schedule's provenance.
func (s *Store) Create(_ context.Context, principal seam.OpaqueID, cmd seam.HeartbeatScheduleCreate, configRevision uint64) (out seam.HeartbeatSchedule, err error) {
	if err = s.valid(); err != nil || !validID(principal) {
		return out, errors.New("heartbeat: create identity is invalid")
	}
	timing, err := NewTiming(cmd.IntervalSeconds, cmd.Cron, cmd.Trigger)
	if err != nil {
		return out, err
	}
	now := time.Now().UTC()
	due := cmd.FirstDueAt.UTC()
	if timing.IsTrigger() {
		// A trigger schedule is not due until a notice fires it; the
		// caller's first_due_at does not apply.
		due = time.Time{}
	} else if timing.IsCron() {
		// A cron schedule is first due at its next fire time; the caller's
		// first_due_at does not apply.
		if due, err = timing.First(now); err != nil {
			return out, err
		}
		due = due.UTC()
	}
	if err = validateScheduleInput(cmd.StandingAgentID, cmd.Destination, cmd.Binding, cmd.RouteModel, configRevision, timing, cmd.Prompt, due); err != nil {
		return out, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err = s.loadLocked(); err != nil {
		return out, err
	}
	count := 0
	for _, item := range s.schedules {
		if item.PrincipalID == principal {
			count++
		}
	}
	if count >= maxSchedules {
		return out, errors.New("heartbeat: schedule limit reached")
	}
	item := &seam.HeartbeatSchedule{SchemaVersion: seam.HeartbeatScheduleSchema, ScheduleID: seam.NewOpaqueID(), PrincipalID: principal, Revision: 1, StandingAgentID: cmd.StandingAgentID, Destination: cmd.Destination, Binding: cmd.Binding, RouteModel: cmd.RouteModel, ExpectedConfigRevision: configRevision, IntervalSeconds: cmd.IntervalSeconds, Cron: cmd.Cron, Trigger: timing.Trigger(), Prompt: cmd.Prompt, Enabled: cmd.Enabled, NextDueAt: due, CreatedAt: now, UpdatedAt: now}
	s.schedules[string(item.ScheduleID)] = item
	if err = s.persistLocked(); err != nil {
		delete(s.schedules, string(item.ScheduleID))
		return out, err
	}
	s.log.Info("heartbeat.schedule_created", append(append([]any{"schedule_id", item.ScheduleID, "agent_id", item.StandingAgentID}, timingFields(item)...),
		"next_due_at", item.NextDueAt, "enabled", item.Enabled, "command_id", cmd.CommandID)...)
	out = *item
	out.Trigger = cloneTrigger(item.Trigger)
	return out, nil
}

// Delete removes a schedule. Its in-memory occurrences stay: a wake already
// admitted for it must still validate its producer and finish.
func (s *Store) Delete(_ context.Context, principal seam.OpaqueID, cmd seam.HeartbeatScheduleDelete) error {
	if err := s.valid(); err != nil || !validID(principal) || !validID(cmd.ScheduleID) {
		return errors.New("heartbeat: delete identity is invalid")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.loadLocked(); err != nil {
		return err
	}
	item, err := s.scheduleLocked(string(principal), string(cmd.ScheduleID))
	if err != nil {
		return err
	}
	delete(s.schedules, string(cmd.ScheduleID))
	s.alertsMoved = s.alertsMoved || item.BadRun != nil
	if err = s.persistLocked(); err != nil {
		s.schedules[string(cmd.ScheduleID)] = item
		return err
	}
	s.log.Info("heartbeat.schedule_deleted", "receipt", true, "schedule_id", cmd.ScheduleID, "principal_id", principal, "revision", item.Revision, "command_id", cmd.CommandID)
	return nil
}

// Update merges the settings a command names into one saved schedule; a nil field
// is unchanged. An edit therefore cannot overwrite what an older form snapshot
// held: the saved target, binding and route stay as they are, timing arrives as
// one whole choice (interval, cron or trigger) only when it changed, and the
// pause reason stays unless this command names Enabled. It merges onto the item
// as it is now saved, under the lock that saves it, so a pause that landed since
// the caller's read is kept. configRevision is as for Create: the configuration
// revision the caller qualified the saved agent against; a pause-only command
// qualified nothing, so it keeps the revision saved at the moment it applies.
func (s *Store) Update(_ context.Context, principal seam.OpaqueID, cmd seam.HeartbeatScheduleUpdate, configRevision uint64) (out seam.HeartbeatSchedule, err error) {
	if err = s.valid(); err != nil || !validID(principal) || !validID(cmd.ScheduleID) {
		return out, errors.New("heartbeat: update identity is invalid")
	}
	// Count the timing fields the command carries, not their values: an empty or
	// zero field is still a supplied choice, so interval_seconds 0 beside a cron
	// is two choices and is refused rather than read as the cron alone.
	supplied := 0
	for _, given := range []bool{cmd.IntervalSeconds != nil, cmd.Cron != nil, cmd.Trigger != nil} {
		if given {
			supplied++
		}
	}
	timingGiven := supplied > 0
	if supplied > 1 {
		s.log.Info("heartbeat.schedule_update_refused", "receipt", true, "schedule_id", cmd.ScheduleID, "timing_fields_supplied", supplied, "cause", "an update carries one whole timing choice, not several")
		return out, errors.New("heartbeat: a schedule has exactly one of interval_seconds, cron or trigger, not more")
	}
	if !timingGiven && cmd.Prompt == nil && cmd.Enabled == nil {
		return out, errors.New("heartbeat: update names no setting to change")
	}
	fields := make([]string, 0, 3)
	if timingGiven {
		fields = append(fields, "timing")
	}
	if cmd.Prompt != nil {
		fields = append(fields, "prompt")
	}
	if cmd.Enabled != nil {
		fields = append(fields, "enabled")
	}
	// Validate the whole timing before taking the lock: exactly one nonempty
	// choice replaces the saved timing entire.
	var edited Timing
	if timingGiven {
		var interval int64
		var cron string
		if cmd.IntervalSeconds != nil {
			interval = *cmd.IntervalSeconds
		}
		if cmd.Cron != nil {
			cron = *cmd.Cron
		}
		if edited, err = NewTiming(interval, cron, cmd.Trigger); err != nil {
			return out, err
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err = s.loadLocked(); err != nil {
		return out, err
	}
	item, err := s.scheduleLocked(string(principal), string(cmd.ScheduleID))
	if err != nil {
		return out, err
	}
	prompt, enabled := item.Prompt, item.Enabled
	if cmd.Prompt != nil {
		prompt = *cmd.Prompt
	}
	if cmd.Enabled != nil {
		enabled = *cmd.Enabled
	}
	timing, due, dueCause := Timing{}, item.NextDueAt, "kept"
	if timingGiven {
		timing = edited
		if !sameTiming(item, edited) {
			// The timing changed: the old due time no longer means anything.
			if due, err = edited.First(time.Now()); err != nil {
				return out, err
			}
			due, dueCause = due.UTC(), "first_after_retime"
		}
	} else if timing, err = savedTiming(item); err != nil {
		// An edit that names no timing keeps the saved timing and its due
		// time exactly as they are; it does not re-derive them. A saved choice
		// that no longer resolves on its own (a leap-day cron whose next fire
		// has moved past the search horizon) still has a live schedule, so the
		// edit must not fail over it. Only a schedule saved with no readable
		// timing at all is refused, and it says so.
		s.log.Error("heartbeat.schedule_update_refused", "schedule_id", cmd.ScheduleID, "fields", fields, "cause", err.Error(), "effect", "saved timing unreadable; edit not applied")
		return out, err
	}
	if PauseOnly(cmd) {
		// A lone pause qualified nothing, so it has no revision of its own to
		// write: the one saved now stands, even if a qualified save landed
		// after the caller read the schedule.
		configRevision = item.ExpectedConfigRevision
	}
	if err = validateScheduleInput(item.StandingAgentID, item.Destination, item.Binding, item.RouteModel, configRevision, timing, prompt, due); err != nil {
		return out, err
	}
	previous := *item
	item.Prompt, item.Enabled = prompt, enabled
	if cmd.Enabled != nil {
		// Only an explicit Enabled decides why the schedule is off: an edit
		// that leaves it unnamed keeps Pause all's reason, so Resume all
		// still finds the schedule.
		item.PausedBy = ""
		if !enabled {
			item.PausedBy = seam.HeartbeatPausedByOperator
		}
	}
	if timingGiven {
		applyTiming(item, timing)
	}
	item.ExpectedConfigRevision = configRevision
	item.NextDueAt, item.UpdatedAt = due, time.Now().UTC()
	item.Revision++
	s.alertsMoved = s.alertsMoved || item.BadRun != nil // the alert names the prompt
	if err = s.persistLocked(); err != nil {
		*item = previous
		s.log.Error("heartbeat.schedule_update_failed", "schedule_id", cmd.ScheduleID, "fields", fields, "cause", err.Error(), "effect", "schedule unchanged; edit not saved")
		return out, err
	}
	s.log.Info("heartbeat.schedule_updated", append(append([]any{"schedule_id", item.ScheduleID, "revision", item.Revision, "fields", fields, "enabled", item.Enabled, "paused_by", item.PausedBy}, timingFields(item)...),
		"next_due_at", item.NextDueAt, "due", dueCause, "command_id", cmd.CommandID)...)
	return s.scheduleView(item), nil
}

// PauseOnly reports whether a command asks for nothing but a pause: an explicit
// disable with no setting to save. Such a command is neither qualified nor
// stamped with a configuration revision.
func PauseOnly(cmd seam.HeartbeatScheduleUpdate) bool {
	return cmd.Enabled != nil && !*cmd.Enabled && cmd.Prompt == nil && cmd.IntervalSeconds == nil && cmd.Cron == nil && cmd.Trigger == nil
}

// savedTiming is a schedule's timing as it is saved, built without asking what
// its next fire time is: a prompt-only edit keeps the live timing and due time
// untouched even when a saved cron's next fire now lies outside the search
// horizon (Cron.Next refuses that, and that refusal is not this edit's
// question). The expression itself is still parsed, so the choice handed on is
// a real one.
func savedTiming(item *seam.HeartbeatSchedule) (Timing, error) {
	switch {
	case item.Trigger != nil:
		return Timing{trigger: cloneTrigger(item.Trigger)}, nil
	case item.Cron != "":
		cron, err := ParseCron(item.Cron)
		if err != nil {
			return Timing{}, err
		}
		return Timing{cron: cron}, nil
	case item.IntervalSeconds != 0:
		return Timing{interval: time.Duration(item.IntervalSeconds) * time.Second}, nil
	}
	return Timing{}, errors.New("heartbeat: the saved schedule has no timing to keep")
}

// applyTiming writes t's one whole choice onto a schedule, saved in the form
// NewTiming normalized it to.
func applyTiming(item *seam.HeartbeatSchedule, t Timing) {
	interval, cron := int64(t.interval/time.Second), ""
	if t.cron != nil {
		cron = t.cron.expr
	}
	item.IntervalSeconds, item.Cron, item.Trigger = interval, cron, t.Trigger()
}

// sameTiming reports whether a saved schedule already carries t, compared in
// normalized form. A retime that names the same choice keeps the due time, so a
// trigger's waiting notice survives an edit that repeats its timing.
func sameTiming(item *seam.HeartbeatSchedule, t Timing) bool {
	saved, err := NewTiming(item.IntervalSeconds, item.Cron, item.Trigger)
	if err != nil {
		return false
	}
	if saved.interval != t.interval || (saved.cron == nil) != (t.cron == nil) {
		return false
	}
	if saved.cron != nil && saved.cron.expr != t.cron.expr {
		return false
	}
	return reflect.DeepEqual(saved.Trigger(), t.Trigger())
}
