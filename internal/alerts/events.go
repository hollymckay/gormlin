package alerts

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/jeffpierce/gormlin/internal/jobfiles"
	"github.com/jeffpierce/gormlin/internal/seam"
)

// Record adds (or replaces, by ID) an event the owner of the situation
// observed in this process, such as a policy park. Recorded events end with
// the process; held and finished DAG jobs are rebuilt from the jobs home.
func (s *Store) Record(event seam.AlertEvent) {
	if event.ID == "" {
		s.log.Warn("alerts event rejected: no id", "module", "alerts", "kind", event.EventKind, "effect", "the event was dropped and no alert will show", "cause", "caller supplied an empty event id")
		return
	}
	if event.ObservedAt == "" {
		event.ObservedAt = nowText()
	}
	s.mu.Lock()
	s.recorded[event.ID] = event
	s.mu.Unlock()
	s.changed()
	s.log.Info("alerts event recorded", "module", "alerts", "event_id", event.ID, "event_kind", event.EventKind, "policy_park", event.PolicyParkID)
}

// AddDerivedEvents installs a source of events that its owner derives from its
// own durable record on every read (the usage log's session-budget crossings,
// the goal files' blocked goals, the schedules' bad runs), so they are the same after a restart. Install
// each before the deliveries start.
func (s *Store) AddDerivedEvents(source func(context.Context) []seam.AlertEvent) {
	s.mu.Lock()
	s.derived = append(s.derived, source)
	s.mu.Unlock()
}

// Retire removes a recorded event once its situation is settled.
func (s *Store) Retire(eventID string) {
	s.mu.Lock()
	_, had := s.recorded[eventID]
	delete(s.recorded, eventID)
	delete(s.ceilings, eventID)
	s.mu.Unlock()
	if had {
		s.changed()
	}
	s.log.Info("alerts event retired", "module", "alerts", "event_id", eventID, "was_recorded", had)
}

func (s *Store) Events(ctx context.Context) ([]seam.AlertEvent, error) {
	if s == nil || s.homes == nil {
		return nil, fmt.Errorf("alerts: event authority unavailable")
	}
	return s.events(s.deliveryRuns)
}

// events merges events derived from the jobs home with recorded ones;
// a recorded event wins over a derived one with the same ID.
type runSource func() ([]jobfiles.Job, error)

func (s *Store) events(runs runSource) ([]seam.AlertEvent, error) {
	out, _, _, err := s.eventsTimed(runs)
	return out, err
}

// eventsTimed is events plus how long the Jobs-home read and the owners' derived
// sources each took (ms), so the prime's log line says which one waited.
func (s *Store) eventsTimed(runs runSource) (events []seam.AlertEvent, jobsMs, derivedMs int64, err error) {
	jobsStarted := time.Now()
	derived, err := jobEvents(runs)
	jobsMs = time.Since(jobsStarted).Milliseconds()
	if err != nil {
		return nil, jobsMs, 0, err
	}
	byID := map[string]seam.AlertEvent{}
	for _, e := range derived {
		byID[e.ID] = e
	}
	s.mu.Lock()
	sources := append([]func(context.Context) []seam.AlertEvent(nil), s.derived...)
	s.mu.Unlock()
	derivedStarted := time.Now()
	for _, source := range sources {
		for _, e := range source(context.Background()) {
			byID[e.ID] = e
		}
	}
	derivedMs = time.Since(derivedStarted).Milliseconds()
	s.mu.Lock()
	for id, e := range s.recorded {
		byID[id] = e
	}
	s.mu.Unlock()
	out := make([]seam.AlertEvent, 0, len(byID))
	for _, e := range byID {
		e.NoticeTitle, e.NoticeBody = noticeText(e)
		out = append(out, e)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].ObservedAt != out[j].ObservedAt {
			return out[i].ObservedAt > out[j].ObservedAt
		}
		return out[i].ID > out[j].ID
	})
	return out, jobsMs, derivedMs, nil
}

// jobEvents turns DAG jobs into alerts: held is a waiting task, failed is a
// failed run, done is a completed run. The kind of an event is its state, so
// a job that moves on stops being a hold on the next read. Only envelope fields
// are read, so no run body is copied (every read of the alert list and every
// delivery pass used to copy every Jobs run's body).
func jobEvents(runs runSource) ([]seam.AlertEvent, error) {
	jobs, err := runs()
	if err != nil {
		return nil, fmt.Errorf("alerts: list dag jobs: %w", err)
	}
	out := make([]seam.AlertEvent, 0, len(jobs))
	for _, job := range jobs {
		at := job.UpdatedAt.UTC().Format(time.RFC3339Nano)
		e := seam.AlertEvent{Source: "jobs", RunID: job.ID, Reason: job.Cause, ObservedAt: at}
		switch job.State {
		case jobfiles.StateHeld:
			e.ID, e.HoldID, e.HoldGeneration, e.EventKind = "hold:"+job.ID, job.ID, 1, seam.AlertTaskHolding
			if e.Reason == "" {
				e.Reason = "operator_wait"
			}
		case jobfiles.StateFailed:
			e.ID, e.EventKind = "failed:"+job.ID, seam.AlertTaskFailed
		case jobfiles.StateDone:
			e.ID, e.EventKind = "run:"+job.ID, seam.AlertDAGComplete
			e.Reason = job.State
		default:
			continue
		}
		out = append(out, e)
	}
	return out, nil
}

func (s *Store) historyRuns() ([]jobfiles.Job, error) {
	return s.homes.Jobs.ListEnvelopes(jobfiles.TrackedDAGKind)
}

func (s *Store) deliveryRuns() ([]jobfiles.Job, error) {
	var exact []string
	s.mu.Lock()
	for event, pin := range s.discord {
		if pin.State == "pending" && !pin.ReplayUncertain {
			if id := eventRun(event); id != "" {
				exact = append(exact, id)
			}
		}
	}
	s.mu.Unlock()
	return s.homes.Jobs.LiveRunAlerts(exact)
}

// Resolving a click must not enroll the old event for a new delivery.
func (s *Store) liveRuns(event string) runSource {
	return func() ([]jobfiles.Job, error) {
		var exact []string
		if id := eventRun(event); id != "" {
			exact = []string{id}
		}
		return s.homes.Jobs.LiveRunAlerts(exact)
	}
}

func eventRun(event string) string {
	prefix, id, _ := strings.Cut(event, ":")
	if prefix == "run" || prefix == "failed" {
		return id
	}
	return ""
}
