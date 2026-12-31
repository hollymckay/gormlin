package alerts

import (
	"context"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/jeffpierce/gormlin/internal/homes"
	"github.com/jeffpierce/gormlin/internal/seam"
	"github.com/jeffpierce/gormlin/internal/statewatch"
)

// Store holds alert preferences (settings.json, section "alerts"), the alert
// list, the preference revision seen by the page, and the delivery state per
// event and channel. Events are rebuilt from jobs and the usage log, or
// recorded by their owners in process; delivery state is a view of the alert
// delivery home (alerts/<YYYY-MM>.jsonl).
type Store struct {
	homes *homes.Homes
	log   *slog.Logger

	mu       sync.Mutex
	revision uint64
	recorded map[string]seam.AlertEvent
	// ceilings holds the rule each recorded ceiling event reached, by event id,
	// for the toast's words and its one-toast-per-ceiling rule.
	ceilings      map[string]CeilingStop
	deliveries    map[string]*deliveryState
	discord       map[string]*discordPin
	discordPrimed string
	attempts      map[string]*discordAttempt
	derived       []func(context.Context) []seam.AlertEvent
	// loadOnce folds the alert delivery home (alerts/<YYYY-MM>.jsonl) into
	// deliveries and discord at the first prime.
	loadOnce sync.Once
	sink     stateSinkRef
	// watch raises the in-process subscribers of the alert view (changes.go).
	watch statewatch.Hub
}

func NewStore(l *homes.Homes, log *slog.Logger) *Store {
	if log == nil {
		log = slog.Default()
	}
	return &Store{homes: l, log: log, revision: 1,
		recorded: map[string]seam.AlertEvent{}, ceilings: map[string]CeilingStop{}, deliveries: map[string]*deliveryState{},
		discord: map[string]*discordPin{}, attempts: map[string]*discordAttempt{}}
}

func defaultEnabled(kind seam.AlertEventKind, channel seam.AlertChannel) bool {
	if channel == seam.AlertInApp {
		return true
	}
	if channel == seam.AlertBadge {
		return true
	}
	// Only a hold and a ceiling stop interrupt by default; a toast for any other
	// kind is one the operator switches on.
	if channel == seam.AlertOSToast {
		return kind == seam.AlertTaskHolding || kind == seam.AlertCeilingReached
	}
	return kind == seam.AlertTaskHolding || kind == seam.AlertCeilingReached || kind == seam.AlertTaskFailed || kind == seam.AlertDAGComplete
}

func (s *Store) Preferences(ctx context.Context) ([]seam.AlertPreference, error) {
	if s == nil || s.homes == nil {
		return nil, fmt.Errorf("alerts: preference authority unavailable")
	}
	return s.readPreferences()
}

// Revision counts alert state changes in this process, starting at 1.
func (s *Store) Revision(ctx context.Context) (uint64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.revision, nil
}

func (s *Store) Apply(ctx context.Context, cmd seam.AlertPreferenceCommand) (seam.AlertApplyReceipt, error) {
	if err := preferenceError(cmd.EventKind, cmd.Channel); err != nil {
		s.log.Info("alerts preference refused", "module", "alerts", "event_kind", cmd.EventKind, "channel", cmd.Channel, "decision", "not_saved", "cause", err.Error())
		return seam.AlertApplyReceipt{}, err
	}
	if s == nil || s.homes == nil {
		return seam.AlertApplyReceipt{}, fmt.Errorf("alerts: preference authority unavailable")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.writePreference(cmd.EventKind, cmd.Channel, cmd.Enabled); err != nil {
		return seam.AlertApplyReceipt{}, err
	}
	s.revision++
	s.log.Info("alerts preference applied", "module", "alerts", "resulting_revision", s.revision, "event_kind", cmd.EventKind, "channel", cmd.Channel, "enabled", cmd.Enabled)
	return seam.AlertApplyReceipt{ResultingRevision: s.revision, Outcome: "applied", Message: "Alert preference saved."}, nil
}

func nowText() string { return time.Now().UTC().Format(time.RFC3339Nano) }
