package alerts

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jeffpierce/gormlin/internal/seam"
)

// discordPin is the destination one event was pinned to and where its Discord
// notification stands. In process only: a restart ends unresolved sends.
type discordPin struct {
	Destination seam.DiscordDestination
	State       string
	RemoteID    string
	LastError   string
	NextAttempt time.Time
	UpdatedAt   string
	// Resend marks a notice whose create was in flight when the last process
	// ended: it is sent again with its nonce.
	Resend          bool
	ReplayUncertain bool
}

type discordAttempt struct {
	EventID, State, RemoteID, Cause string
	Started, Finished               string
}

func (s *Store) PrimeChannelDelivery(ctx context.Context, channel seam.AlertChannel) error {
	s.loadDeliveryLog()
	read := time.Now()
	events, jobsMs, derivedMs, err := s.eventsTimed(s.deliveryRuns)
	if err != nil {
		return err
	}
	eventsMs := time.Since(read).Milliseconds()
	now := nowText()
	push := &pinPush{reason: "primed_at_startup"}
	defer s.flushPin(push)
	s.mu.Lock()
	defer s.mu.Unlock()
	if channel == seam.AlertDiscord {
		s.discordPrimed = now
	}
	primed := 0
	for _, event := range events {
		key := deliveryKey(event.ID, channel)
		if _, ok := s.deliveries[key]; ok {
			continue
		}
		// No line for this event on this channel: it existed before this
		// startup and was never notified. That follows from the log at every
		// start, so it is a view and not a line.
		s.deliveries[key] = &deliveryState{State: "skipped_startup", Created: now}
		primed++
		if channel == seam.AlertDiscord {
			if _, ok := s.discord[event.ID]; !ok {
				s.discord[event.ID] = &discordPin{State: "skipped_startup", UpdatedAt: now}
				push.moved, push.state = true, "skipped_startup"
			}
		}
	}
	s.log.Info("alerts channel primed", "module", "alerts", "channel", channel, "events", len(events), "skipped_startup", primed,
		"events_read_ms", eventsMs, "jobs_read_ms", jobsMs, "derived_read_ms", derivedMs)
	return nil
}

// RecoverDiscordNotificationAttempts has nothing left to do: the delivery log
// load already turned every notice still pending when the last process ended
// into an interrupted one, and held every notice whose create was in flight for
// a re-send (discord_resend.go).
func (s *Store) RecoverDiscordNotificationAttempts(ctx context.Context) error { return nil }

func (s *Store) PinDiscordNotification(ctx context.Context, eventID string, destination seam.DiscordDestination) (seam.DiscordDestination, error) {
	push := &pinPush{event: eventID}
	defer s.flushPin(push)
	s.mu.Lock()
	defer s.mu.Unlock()
	pin, ok := s.discord[eventID]
	if !ok {
		s.discord[eventID] = &discordPin{Destination: destination, State: "pending", UpdatedAt: nowText()}
		push.moved, push.state, push.reason = true, "pending", "pinned"
		return destination, nil
	}
	if pin.Resend && sameAlertChannel(pin.Destination, destination) {
		pin.Destination, pin.UpdatedAt = destination, nowText()
		push.moved, push.state, push.reason = true, pin.State, "resend_destination"
	}
	if pin.State == "pending" && pin.Destination.BotID == "" && destination.BotID != "" && sameAlertDestination(pin.Destination, destination) {
		pin.Destination.BotID = destination.BotID
		pin.UpdatedAt = nowText()
		push.moved, push.state, push.reason = true, pin.State, "bot_pinned"
	}
	return pin.Destination, nil
}

func (s *Store) MarkDiscordNotification(ctx context.Context, eventID string, destination seam.DiscordDestination, state, cause string) error {
	if state != "skipped_disabled" {
		return fmt.Errorf("alerts: invalid Discord notification state %q", state)
	}
	push := &pinPush{event: eventID, state: state, reason: "marked"}
	defer s.flushPin(push)
	s.mu.Lock()
	defer s.mu.Unlock()
	pin, ok := s.discord[eventID]
	if !ok {
		s.discord[eventID] = &discordPin{Destination: destination, State: state, LastError: cause, UpdatedAt: nowText()}
		push.moved = true
		return nil
	}
	if pin.State == "pending" {
		pin.State, pin.LastError, pin.UpdatedAt = state, cause, nowText()
		push.moved = true
	}
	return nil
}

func (s *Store) BeginDiscordNotificationAttempt(ctx context.Context, eventID string, kind seam.AlertEventKind, destination seam.DiscordDestination, attemptID seam.OpaqueID, credentialGeneration int64) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	pin, ok := s.discord[eventID]
	if !ok || pin.State != "pending" || pin.Destination != destination {
		return errors.New("alerts: Discord notification destination is no longer the retained pending destination")
	}
	// The sending line is durable before the create leaves, so a restart can
	// say whether the create was in flight.
	if err := s.appendDeliveryLine(deliveryLine{EventID: eventID, EventKind: kind, Channel: seam.AlertDiscord, State: "sending",
		Destination: &destination, At: time.Now().UTC()}); err != nil {
		return err
	}
	now := nowText()
	pin.State, pin.LastError, pin.UpdatedAt, pin.Resend = "sending", "", now, false
	s.attempts[eventID+"\x00"+string(attemptID)] = &discordAttempt{EventID: eventID, State: "sending", Started: now}
	if d, ok := s.deliveries[deliveryKey(eventID, seam.AlertDiscord)]; ok {
		d.State, d.LastError = "sending", ""
		d.Attempts++
	}
	s.log.Info("alerts discord attempt begun", "module", "alerts", "event_id", eventID, "attempt_id", attemptID, "config_revision", destination.ConfigRev, "credential_generation", credentialGeneration)
	return nil
}

func (s *Store) DiscordNotificationCanAttempt(ctx context.Context, eventID string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	pin, ok := s.discord[eventID]
	if !ok {
		// Destination resolution may have failed before a pin existed.
		return true
	}
	if pin.State != "pending" || pin.ReplayUncertain {
		return false
	}
	return pin.NextAttempt.IsZero() || !time.Now().UTC().Before(pin.NextAttempt)
}

// NextDiscordAttempt is the earliest future moment a rate-limited pending
// notice may be sent again; false when none waits on a time. A notice whose
// moment has passed waits on its session instead.
func (s *Store) NextDiscordAttempt() (time.Time, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now().UTC()
	var next time.Time
	for _, pin := range s.discord {
		if pin.State == "pending" && !pin.ReplayUncertain && pin.NextAttempt.After(now) && (next.IsZero() || pin.NextAttempt.Before(next)) {
			next = pin.NextAttempt
		}
	}
	return next, !next.IsZero()
}

func (s *Store) NoteDiscordNotification(ctx context.Context, eventID, cause string) error {
	push := &pinPush{event: eventID, state: "pending", reason: "cause_noted"}
	defer s.flushPin(push)
	s.mu.Lock()
	defer s.mu.Unlock()
	if pin, ok := s.discord[eventID]; ok && pin.State == "pending" {
		pin.LastError, pin.UpdatedAt = cause, nowText()
		push.moved = true
	}
	return nil
}

func (s *Store) FinishDiscordNotificationAttempt(ctx context.Context, eventID string, kind seam.AlertEventKind, attemptID seam.OpaqueID, state, remoteID, cause string, retryAfter time.Duration) error {
	if state != "delivered" && state != "failed" && state != "interrupted" && state != "pending" {
		return fmt.Errorf("alerts: invalid Discord notification result %q", state)
	}
	now := nowText()
	push := &pinPush{event: eventID, state: state, reason: "attempt_finished"}
	defer s.flushPin(push)
	s.mu.Lock()
	defer s.mu.Unlock()
	if a, ok := s.attempts[eventID+"\x00"+string(attemptID)]; ok && a.State == "sending" {
		a.State, a.RemoteID, a.Cause, a.Finished = state, remoteID, cause, now
	}
	pin, ok := s.discord[eventID]
	if ok && pin.State == "sending" {
		pin.State, pin.RemoteID, pin.LastError, pin.UpdatedAt = state, remoteID, cause, now
		pin.NextAttempt = time.Time{}
		if state == "pending" {
			if retryAfter <= 0 {
				retryAfter = 2 * time.Second
			}
			pin.NextAttempt = time.Now().UTC().Add(retryAfter)
		}
	}
	if d, ok := s.deliveries[deliveryKey(eventID, seam.AlertDiscord)]; ok {
		d.State, d.LastError = state, cause
		d.Delivered = ""
		if state == "delivered" {
			d.Delivered = now
		}
	}
	if err := s.appendDeliveryLine(deliveryLine{EventID: eventID, EventKind: kind, Channel: seam.AlertDiscord, State: state, RemoteID: remoteID, Cause: cause, At: time.Now().UTC()}); err != nil {
		// The in-memory pin and delivery already moved and no line pushed them: tell the page here.
		push.moved, push.reason = true, "attempt_finished_line_not_written"
		return err
	}
	s.log.Info("alerts discord attempt finished", "module", "alerts", "event_id", eventID, "attempt_id", attemptID, "state", state, "retry_after", retryAfter, "cause", cause)
	return nil
}

// pinPush records, under s.mu, that a pin write changed what the alert list shows; flushPin runs after the unlock
// (it is deferred before the lock is taken), logs the cause and tells the page once. The writes that append a
// delivery line push from appendDeliveryLine; these are the ones that do not.
type pinPush struct {
	event, state, reason string
	moved                bool
}

func (s *Store) flushPin(p *pinPush) {
	if !p.moved {
		return
	}
	s.log.Info("alerts discord pin pushed", "module", "alerts", "event_id", p.event, "state", p.state, "reason", p.reason)
	s.changed()
}
