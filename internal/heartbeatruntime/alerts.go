package heartbeatruntime

import (
	"context"
	"strings"
	"time"

	"github.com/jeffpierce/gormlin/internal/heartbeat"
	"github.com/jeffpierce/gormlin/internal/seam"
)

// ScheduleAlerts is one alert event for each schedule whose last bad run no
// later run has made good. The events are derived from the saved schedules on
// every read, so a restart shows the same ones. Each bad run is its own event.
func (s *Service) ScheduleAlerts(ctx context.Context) []seam.AlertEvent {
	if s == nil || s.Store == nil {
		return nil
	}
	schedules, err := s.Store.BadRuns(ctx, s.Endpoint.PrincipalID)
	if err != nil {
		// The scheduler's own reads fail the same way and report it.
		s.Logger.Debug("heartbeat.alerts_not_read", "module", "heartbeat", "cause", err.Error(), "effect", "schedules with a bad run are missing from the alerts until the schedules read again")
		return nil
	}
	out := make([]seam.AlertEvent, 0, len(schedules))
	for _, item := range schedules {
		out = append(out, scheduleAlert(item))
	}
	return out
}

func scheduleAlert(item seam.HeartbeatSchedule) seam.AlertEvent {
	return seam.AlertEvent{ID: "schedule-run:" + string(item.ScheduleID) + ":" + string(item.BadRun.OccurrenceID),
		EventKind: seam.AlertScheduleRun, Source: "schedules", StandingAgentID: string(item.StandingAgentID),
		Title:      "\"" + promptLine(item.Prompt) + "\"",
		Reason:     badRunWords(*item.BadRun),
		ObservedAt: item.BadRun.Since.UTC().Format(time.RFC3339Nano)}
}

// promptLine names a schedule by its prompt's first line.
func promptLine(prompt seam.Content) string {
	for _, block := range prompt.Blocks {
		for line := range strings.Lines(block.Text) {
			if line = strings.TrimSpace(line); line != "" {
				return line
			}
		}
	}
	return "a schedule"
}

// causeWords are the causes this package gives a run's end, in plain words.
var causeWords = map[string]string{
	"destination_unavailable":       "The conversation it writes to no longer exists.",
	"agent_unavailable":             "Its agent could not be found.",
	"agent_disabled":                "Its agent is turned off.",
	"configuration_unavailable":     "Gormlin could not read its settings to start it.",
	"producer_unavailable":          "Gormlin could not put it in the agent's inbox.",
	"wake_admission_failed":         "Gormlin could not put it in the agent's inbox.",
	"occurrence_attach_failed":      "Gormlin could not record that it was put in the agent's inbox.",
	"not_queued_before_restart":     "Gormlin was closed before the run started, and it was too late to start it afterwards.",
	"inbox_delivery_failed":         "Gormlin could not start the run from the agent's inbox.",
	heartbeat.RestartHoldReason:     "Gormlin was closed or its conversation was deleted while the run was waiting or working. It may have partly run.",
	string(seam.OutcomeFailed):      "The run failed without giving a cause.",
	string(seam.OutcomeHeld):        "The run was put on hold without giving a cause.",
	string(seam.OutcomeInterrupted): "The run was cut off without giving a cause.",
}

// badRunWords says in plain words how the latest bad run ended and why. A cause
// of this package reads as a sentence, followed by what was observed; any other
// is the turn's own message without its code.
func badRunWords(run seam.HeartbeatBadRun) string {
	code, detail, _ := strings.Cut(run.Reason, ": ")
	words := causeWords[code]
	switch {
	case words == "" && strings.HasPrefix(code, "ERR-") && detail != "":
		return detail
	case words == "":
		return run.Reason
	case strings.HasSuffix(detail, context.DeadlineExceeded.Error()):
		return words + " The last try got no answer in time."
	case strings.Contains(detail, "ERR-"):
		_, message, _ := strings.Cut(detail[strings.Index(detail, "ERR-"):], ": ")
		return strings.TrimSpace(words + " " + message)
	case detail != "" && strings.Contains(detail, " "):
		return words + " Last error: " + detail
	}
	return words
}
