package heartbeatruntime

import (
	"context"
	"log/slog"
	"time"

	"github.com/jeffpierce/gormlin/internal/heartbeat"
	"github.com/jeffpierce/gormlin/internal/seam"
)

// qualifyTimeout bounds each of a run's checks before it is queued.
const qualifyTimeout = 900 * time.Millisecond

// pausedBeforeQueue ends a run that Pause stopped before it was queued.
const pausedBeforeQueue = "paused_before_queue"

// claimSchedule settles the schedule's last run from its result, or goes on
// queueing it, then claims a due run and queues its wake. Every step is a
// separate in-process call; a claimed run that could not be queued stays
// pending and is tried again until the next run is due. A watch has no next due
// time, so its run ends at once when its conversation is gone, and otherwise
// waits until the next notice makes the watch due.
func (s *Service) claimSchedule(schedule seam.HeartbeatSchedule, now time.Time) {
	unlock, err := s.own(s.Lifetime)
	if err != nil {
		return
	}
	defer unlock()
	if schedule.LastOccurrenceID != "" {
		last, err := s.Store.ReadOccurrence(s.Lifetime, schedule.PrincipalID, schedule.LastOccurrenceID)
		if err == nil && last.State == seam.HeartbeatOccurrencePending && last.Resolution == "" {
			s.resumeQueueing(schedule, last, now)
			return
		}
		if err == nil {
			s.reconcile(last)
		}
	}
	// A zero NextDueAt is a trigger schedule nothing has fired: not due.
	if !schedule.Enabled || schedule.NextDueAt.IsZero() || schedule.NextDueAt.After(now) {
		return
	}
	revision, destination, block, err := s.qualify(schedule)
	if err != nil {
		s.notes.Fail(s.Logger, slog.LevelWarn, "master:"+string(schedule.ScheduleID), err.Error(), "heartbeat.master_read_failed", "module", "heartbeat", "schedule_id", schedule.ScheduleID, "effect", "due occurrence not claimed; retried on a backoff", "cause", err.Error())
		s.retryLater()
		return
	}
	s.notes.Recover(s.Logger, "master:"+string(schedule.ScheduleID), "heartbeat.master_read_recovered", "module", "heartbeat", "schedule_id", schedule.ScheduleID)
	claim := seam.HeartbeatScheduleClaim{CommandID: heartbeat.StableClaimCommandID(schedule.ScheduleID, schedule.Revision, schedule.LastDueSequence+1), ScheduleID: schedule.ScheduleID, ExpectedRevision: schedule.Revision, Now: now, CurrentDestination: destination, CurrentBinding: seam.WorkBindingIntent{}, QualifiedConfigRevision: revision}
	result, err := s.Store.ClaimDue(s.Lifetime, schedule.PrincipalID, claim)
	if err != nil {
		s.logHold(schedule, "claim_failed", err)
		return
	}
	s.notes.Recover(s.Logger, "hold:"+string(schedule.ScheduleID), "heartbeat.runtime_hold_recovered", "module", "heartbeat", "schedule_id", schedule.ScheduleID)
	if !result.Claimed || result.Occurrence == nil || heartbeat.RunEnded(*result.Occurrence) {
		return
	}
	if schedule.Trigger != nil && block != nil && block.gone {
		s.endUnqueued(*result.Occurrence, block.text())
		return
	}
	s.queueRun(*result.Occurrence, block)
}

// qualify reads the live configuration and checks the schedule's agent and
// conversation. err is a configuration that could not be read at all.
func (s *Service) qualify(schedule seam.HeartbeatSchedule) (uint64, seam.ConversationCoordinate, *queueBlock, error) {
	ctx, cancel := context.WithTimeout(s.Lifetime, qualifyTimeout)
	defer cancel()
	revision, err := s.currentRevision(ctx)
	if err != nil {
		return 0, schedule.Destination, nil, err
	}
	prepared, prepareErr := s.Configuration.PrepareStandingAgent(ctx, revision, schedule.StandingAgentID)
	// A slow Palace read must not consume the conversation check's time.
	check, done := context.WithTimeout(s.Lifetime, qualifyTimeout)
	defer done()
	destination, block := s.qualifyDue(check, schedule, prepared, prepareErr)
	return revision, destination, block, nil
}

// resumeQueueing goes on with a run that was claimed and not queued, in this
// process or before a restart, until the schedule's next run is due. The
// run keeps the conversation it was claimed for, even if Main has moved since.
func (s *Service) resumeQueueing(schedule seam.HeartbeatSchedule, o seam.HeartbeatOccurrence, now time.Time) {
	due := !schedule.NextDueAt.IsZero() && !schedule.NextDueAt.After(now)
	watch := schedule.Trigger != nil
	// No failed try is noted, so an earlier process claimed this run. It may
	// have queued it, and a turn may have taken it, without saving the link. A
	// failed try may have queued it too: a run that is in the inbox is not
	// ended as never queued.
	if (o.HoldReason == "" || watch && due) && s.recoverWake(o) {
		return
	}
	if !schedule.Enabled {
		s.endUnqueued(o, pausedBeforeQueue)
		return
	}
	if due {
		cause := o.HoldReason
		if cause == "" {
			cause = "not_queued_before_restart"
		}
		s.endUnqueued(o, cause)
		return
	}
	_, _, block, err := s.qualify(schedule)
	if err != nil {
		block = &queueBlock{cause: "configuration_unavailable", err: err}
	}
	if watch && block != nil && block.gone {
		if !s.recoverWake(o) {
			s.endUnqueued(o, block.text())
		}
		return
	}
	s.queueRun(o, block)
}

// queueRun queues the run's wake unless block already says why it cannot be.
func (s *Service) queueRun(o seam.HeartbeatOccurrence, block *queueBlock) {
	if block == nil {
		block = s.admitRun(o)
	}
	key := "queue:" + string(o.OccurrenceID)
	if block == nil {
		s.notes.Recover(s.Logger, key, "heartbeat.queue_recovered", "module", "heartbeat", "schedule_id", o.ScheduleID, "occurrence_id", o.OccurrenceID)
		return
	}
	s.retryLater()
	s.notes.Fail(s.Logger, slog.LevelInfo, key, block.text(), "heartbeat.queue_failed", "module", "heartbeat", "schedule_id", o.ScheduleID, "occurrence_id", o.OccurrenceID,
		"cause", block.text(), "will_retry", true, "effect", "the run is claimed and not queued yet; tried again on a backoff until the next run is due")
	s.Store.NoteQueueFailure(o.OccurrenceID, block.text())
}

// admitRun puts the run's wake in its conversation's inbox and records it. The
// wake's command is the occurrence id, so a repeat after an admission that
// failed late finds the wake already queued instead of queueing a second one.
func (s *Service) admitRun(o seam.HeartbeatOccurrence) *queueBlock {
	producer, err := s.occurrenceProducer(s.Lifetime, o)
	if err != nil {
		return &queueBlock{cause: "producer_unavailable", err: err}
	}
	wake := seam.WakeCreateCommand{CommandID: o.OccurrenceID, ProducerRevision: 1, Source: o.Destination, Destination: o.Destination, Binding: o.Binding, RouteModel: o.RouteModel, ExpectedConfigRevision: o.QualifiedConfigRevision, Input: o.Prompt,
		InboxOrigin: "wake", InboxSourceRef: heartbeatInboxSourceRef(o)}
	admission, err := s.admitWake(s.Lifetime, producer, wake)
	if err != nil {
		return &queueBlock{cause: "wake_admission_failed", err: err}
	}
	return s.attachRun(o, admission.WorkOriginID)
}

// recoverWake returns false only when neither the inbox nor the conversation's
// saved turns hold the run.
func (s *Service) recoverWake(o seam.HeartbeatOccurrence) bool {
	producer, err := s.occurrenceProducer(s.Lifetime, o)
	if err != nil {
		s.resultUnread(o, err)
		return true
	}
	id, taken, err := s.Conversations.FindHeartbeatWake(s.Lifetime, producer, heartbeatInboxSourceRef(o))
	if err != nil {
		s.resultUnread(o, err)
		return true
	}
	if id == "" {
		return false
	}
	if block := s.attachRun(o, id); block != nil {
		s.queueRun(o, block)
		return true
	}
	if taken != nil {
		o.WakeOriginID = id
		end, ended := wakeEnd(*taken, nil)
		if !ended {
			end = seam.HeartbeatOccurrenceResolution{Resolution: seam.HeartbeatResolutionInterrupted, HoldReason: heartbeat.RestartHoldReason}
		}
		s.resolveRun(s.Lifetime, o, end)
	}
	return true
}

func (s *Service) attachRun(o seam.HeartbeatOccurrence, id seam.OpaqueID) *queueBlock {
	// A failed save of the attachment is written again by RetryPendingSave.
	if attached, err := s.Store.AttachOccurrence(s.Lifetime, o.PrincipalID, o.OccurrenceID, id); err != nil && attached.WakeOriginID != id {
		return &queueBlock{cause: "occurrence_attach_failed", err: err}
	}
	s.Logger.Info("heartbeat.inbox_queued", "module", "heartbeat", "schedule_id", o.ScheduleID, "occurrence_id", o.OccurrenceID, "work_origin_id", id, "inbox_item_id", id, "conversation_id", o.Destination.ConversationID)
	return nil
}

func (s *Service) logHold(schedule seam.HeartbeatSchedule, cause string, err error) {
	s.retryLater()
	if s.Logger == nil {
		return
	}
	s.notes.Fail(s.Logger, slog.LevelWarn, "hold:"+string(schedule.ScheduleID), cause, "heartbeat.runtime_hold", "module", "heartbeat", "schedule_id", schedule.ScheduleID, "error", err.Error(), "effect", "due occurrence not claimed; retried on a backoff", "cause", cause)
}

// endUnqueued ends a run as held, or cancelled by Pause. The store logs the end.
func (s *Service) endUnqueued(o seam.HeartbeatOccurrence, cause string) {
	s.notes.Clear("queue:" + string(o.OccurrenceID))
	cmd := seam.HeartbeatOccurrenceResolution{CommandID: resolutionCommandID(o, "unqueued"), OccurrenceID: o.OccurrenceID, Resolution: seam.HeartbeatResolutionHeld, ReferenceID: o.OccurrenceID, HoldReason: cause}
	if cause == pausedBeforeQueue {
		cmd.Resolution = seam.HeartbeatResolutionCancelled
	}
	if _, err := s.Store.ResolveOccurrence(s.Lifetime, o.PrincipalID, cmd); err != nil {
		s.retryLater()
		s.Logger.Warn("heartbeat.occurrence_hold_failed", "module", "heartbeat", "schedule_id", o.ScheduleID, "occurrence_id", o.OccurrenceID, "cause", cause, "hold_error", err.Error(), "effect", "the run is not ended yet; reconsidered on a backoff")
	}
}
