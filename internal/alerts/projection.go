package alerts

import (
	"context"
	"fmt"

	"github.com/jeffpierce/gormlin/internal/seam"
)

type alertProjection struct {
	Revision    uint64
	Preferences []seam.AlertPreference
	Events      []seam.AlertEvent
	Badge       seam.AlertBadgeObservation
}

// readProjection reads preferences, events, Discord delivery state and the
// current hold count at one moment from settings, jobs and process memory.
func (s *Store) readProjection(ctx context.Context, runs runSource) (alertProjection, error) {
	if s == nil || s.homes == nil {
		return alertProjection{}, fmt.Errorf("alerts: projection authority unavailable")
	}
	var out alertProjection
	s.mu.Lock()
	out.Revision = s.revision
	s.mu.Unlock()
	var err error
	if out.Preferences, err = s.readPreferences(); err != nil {
		return out, err
	}
	if out.Events, err = s.events(runs); err != nil {
		return out, err
	}
	s.attachDiscordReceipts(out.Events)
	out.Badge = s.badge(out.Preferences, out.Events)
	return out, nil
}

func (s *Store) attachDiscordReceipts(events []seam.AlertEvent) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range events {
		if pin, ok := s.discord[events[i].ID]; ok {
			events[i].DiscordDelivery = &seam.AlertDeliveryReceipt{State: seam.AlertDeliveryState(pin.State), Reason: pin.LastError, ObservedAt: pin.UpdatedAt}
		} else if s.discordPrimed != "" && eventRun(events[i].ID) != "" && events[i].ObservedAt < s.discordPrimed {
			// Historical runs were skipped at prime. Render that fact on demand.
			events[i].DiscordDelivery = &seam.AlertDeliveryReceipt{State: "skipped_startup", ObservedAt: s.discordPrimed}
		}
	}
}

// badgeCounts names the kinds the badge counts: what waits on the operator (a
// hold, a blocked goal, a request parked at a ceiling). Routine outcomes never
// inflate it, so no badge switch is offered for any other kind.
func badgeCounts(kind seam.AlertEventKind) bool {
	return kind == seam.AlertTaskHolding || kind == seam.AlertGoalBlocked || kind == seam.AlertCeilingReached
}

// badge counts operator holds (held DAG jobs), blocked goals and recorded
// policy parks.
func (s *Store) badge(preferences []seam.AlertPreference, events []seam.AlertEvent) seam.AlertBadgeObservation {
	out := seam.AlertBadgeObservation{Observed: true}
	if preferenceEnabled(preferences, seam.AlertTaskHolding, seam.AlertBadge) {
		for _, event := range events {
			if event.EventKind == seam.AlertTaskHolding && event.HoldID != "" {
				out.WaitingCount++
			}
		}
	} else {
		out.Reason = "The badge preference excludes current task holds."
	}
	// A blocked goal waits on the operator the same way: one per block.
	if preferenceEnabled(preferences, seam.AlertGoalBlocked, seam.AlertBadge) {
		for _, event := range events {
			if event.EventKind == seam.AlertGoalBlocked {
				out.WaitingCount++
			}
		}
	}
	if !preferenceEnabled(preferences, seam.AlertCeilingReached, seam.AlertBadge) {
		return out
	}
	for _, event := range events {
		if event.PolicyParkID != "" {
			out.WaitingCount++
		}
	}
	return out
}
