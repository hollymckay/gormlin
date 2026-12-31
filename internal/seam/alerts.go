package seam

import "context"

const (
	SchemaAlertsRead  = "gormlin.alerts.read.v1"
	SchemaAlertsApply = "gormlin.alerts.apply.v1"
)

type AlertEventKind string

const (
	AlertTaskHolding    AlertEventKind = "dag:task_holding"
	AlertCeilingReached AlertEventKind = "tokens:ceiling_reached"
	AlertTaskFailed     AlertEventKind = "dag:task_failed"
	AlertDAGComplete    AlertEventKind = "dag:completed"
	// AlertSessionBudget warns that a conversation used 80% or 100% of the
	// session token budget. It never holds or stops a turn.
	AlertSessionBudget AlertEventKind = "tokens:budget"
	// AlertAgentNotify is a notice an agent sent through its notify tool: Title
	// and Reason carry the agent's own words.
	AlertAgentNotify AlertEventKind = "agent:notify"
	// AlertGoalBlocked is a goal that stopped continuing and waits for the
	// operator: blocked with a recorded cause, or out of budget. Reason carries
	// that cause; the event ends when the goal is resumed or stopped.
	AlertGoalBlocked AlertEventKind = "goal:blocked"
	// AlertScheduleRun is a schedule whose run ended as failed, interrupted or
	// held. Title names its prompt, Reason says why in plain words. It lasts
	// until the next bad run, a run completes or the operator releases a run.
	AlertScheduleRun AlertEventKind = "schedule:run_failed"
)

var AlertEventKinds = []AlertEventKind{AlertTaskHolding, AlertCeilingReached, AlertTaskFailed, AlertDAGComplete, AlertSessionBudget, AlertAgentNotify, AlertGoalBlocked, AlertScheduleRun}

type AlertChannel string

const (
	AlertInApp   AlertChannel = "in_app"
	AlertBadge   AlertChannel = "badge"
	AlertOSToast AlertChannel = "os_toast"
	AlertDiscord AlertChannel = "discord"
)

var AlertChannels = []AlertChannel{AlertInApp, AlertBadge, AlertOSToast, AlertDiscord}

type AlertPreference struct {
	EventKind AlertEventKind `json:"event_kind"`
	Channel   AlertChannel   `json:"channel"`
	Enabled   bool           `json:"enabled"`
}
type AlertChannelCapability struct {
	Channel   AlertChannel `json:"channel"`
	Supported bool         `json:"supported"`
	Reason    string       `json:"reason"`
	// Degraded: the channel is on and accepts notices, but the operator's OS
	// settings keep them from showing normally; Reason says how.
	Degraded bool `json:"degraded,omitempty"`
}

// NoticeTitle and NoticeBody are the host-worded text of a hold, blocked-goal
// or schedule-run event, from the same mapping as the OS toast; empty for every other kind.
type AlertEvent struct {
	HoldID          string                `json:"hold_id,omitempty"`
	HoldGeneration  int64                 `json:"hold_generation,omitempty"`
	ID              string                `json:"id"`
	EventKind       AlertEventKind        `json:"event_kind"`
	Source          string                `json:"source"`
	RunID           string                `json:"run_id,omitempty"`
	TaskID          string                `json:"task_id,omitempty"`
	AttemptID       string                `json:"attempt_id,omitempty"`
	PolicyParkID    string                `json:"policy_park_id,omitempty"`
	OperationID     string                `json:"operation_id,omitempty"`
	ConversationID  string                `json:"conversation_id,omitempty"`
	GoalID          string                `json:"goal_id,omitempty"`
	StandingAgentID string                `json:"standing_agent_id,omitempty"`
	Reason          string                `json:"reason,omitempty"`
	Title           string                `json:"title,omitempty"`
	NoticeTitle     string                `json:"notice_title,omitempty"`
	NoticeBody      string                `json:"notice_body,omitempty"`
	ObservedAt      string                `json:"observed_at"`
	DiscordDelivery *AlertDeliveryReceipt `json:"discord_delivery,omitempty"`
}

// AlertDeliveryState is the closed set of Discord delivery states the page renders.
type AlertDeliveryState string

const (
	AlertDeliveryPending         AlertDeliveryState = "pending"
	AlertDeliverySending         AlertDeliveryState = "sending"
	AlertDeliveryDelivered       AlertDeliveryState = "delivered"
	AlertDeliveryFailed          AlertDeliveryState = "failed"
	AlertDeliveryInterrupted     AlertDeliveryState = "interrupted"
	AlertDeliverySkippedStartup  AlertDeliveryState = "skipped_startup"
	AlertDeliverySkippedDisabled AlertDeliveryState = "skipped_disabled"
)

type AlertDeliveryReceipt struct {
	State      AlertDeliveryState `json:"state"`
	ObservedAt string             `json:"observed_at,omitempty"`
	Reason     string             `json:"reason,omitempty"`
}
type AlertPreferenceCommand struct {
	EventKind AlertEventKind `json:"event_kind"`
	Channel   AlertChannel   `json:"channel"`
	Enabled   bool           `json:"enabled"`
	Source    string         `json:"-"`
}
type AlertApplyReceipt struct {
	ResultingRevision uint64 `json:"resulting_revision"`
	Outcome           string `json:"outcome"`
	Message           string `json:"message"`
}
type AlertCeiling struct {
	MoneyCeilings []AlertMoneyCeiling   `json:"money_ceilings,omitempty"`
	Target        RequestTarget         `json:"target"`
	Rule          *RequestLimitRule     `json:"rule,omitempty"`
	Summary       *RequestPolicySummary `json:"summary,omitempty"`
	TimeRule      *TimeLimitRule        `json:"time_rule,omitempty"`
	TimeSummary   *TimePolicySummary    `json:"time_summary,omitempty"`
	TimeReason    string                `json:"time_reason,omitempty"`
	MoneyRule     *MoneyLimitRule       `json:"money_rule,omitempty"`
	MoneySummary  *MoneyPolicySummary   `json:"money_summary,omitempty"`
	MoneyReason   string                `json:"money_reason,omitempty"`
	Reason        string                `json:"reason,omitempty"`
}

// Each currency keeps its own exact rule and measurement; a lane may have more
// than one without leaving any of those measurements unobserved.
type AlertMoneyCeiling struct {
	Rule    MoneyLimitRule      `json:"rule"`
	Summary *MoneyPolicySummary `json:"summary,omitempty"`
	Reason  string              `json:"reason,omitempty"`
}

// AlertBadgeObservation is the current operator-facing badge state. Waiting
// is actionable open holds; running work and retained history never inflate it.
// When Observed is false, consumers must present the badge as not observed rather
// than treating the numeric fields as authoritative zeroes.
type AlertBadgeObservation struct {
	WaitingCount   int64  `json:"waiting_count"`
	CeilingStopped bool   `json:"ceiling_stopped"`
	Observed       bool   `json:"observed"`
	Reason         string `json:"reason,omitempty"`
}

// AlertActivationTarget is what the host resolved an OS activation to. It is
// one word: the exact event is available, the hold it
// named has been settled, it has been replaced by a later generation, or the
// target cannot be established at all. A neighbouring event is never selected.
type AlertActivationTarget string

const (
	AlertActivationAvailable   AlertActivationTarget = "available"
	AlertActivationSettled     AlertActivationTarget = "settled"
	AlertActivationReplaced    AlertActivationTarget = "replaced"
	AlertActivationUnavailable AlertActivationTarget = "unavailable"
)

// AlertActivation is the host's resolution of one OS notification activation.
//
// SessionID identifies this host's activation authority across renderer reloads.
// Sequence is monotonic per host process and is how a consumer knows whether it
// has already acted on this activation; the host does not mutate its own state
// on a read to find out. HoldGeneration is the generation the notification
// carried and CurrentHoldGeneration is the one the host holds now, so a
// replacement is visible rather than silently substituted. WindowFocus is the
// window state actually read back after the focus attempt, never the state that
// was asked for.
type AlertActivation struct {
	SessionID             OpaqueID              `json:"session_id,omitempty"`
	Sequence              int64                 `json:"sequence"`
	EventID               string                `json:"event_id"`
	EventKind             AlertEventKind        `json:"event_kind,omitempty"`
	HoldID                string                `json:"hold_id,omitempty"`
	HoldGeneration        int64                 `json:"hold_generation,omitempty"`
	CurrentHoldGeneration int64                 `json:"current_hold_generation,omitempty"`
	HoldState             string                `json:"hold_state,omitempty"`
	RunID                 string                `json:"run_id,omitempty"`
	TaskID                string                `json:"task_id,omitempty"`
	AttemptID             string                `json:"attempt_id,omitempty"`
	PolicyParkID          string                `json:"policy_park_id,omitempty"`
	OperationID           string                `json:"operation_id,omitempty"`
	ConversationID        string                `json:"conversation_id,omitempty"`
	Target                AlertActivationTarget `json:"target"`
	Reason                string                `json:"reason,omitempty"`
	ReceivedAt            string                `json:"received_at"`
	WindowFocus           string                `json:"window_focus"`
}

type AlertsView struct {
	Revision    uint64                   `json:"revision"`
	Preferences []AlertPreference        `json:"preferences"`
	Channels    []AlertChannelCapability `json:"channels"`
	Events      []AlertEvent             `json:"events"`
	Ceilings    []AlertCeiling           `json:"ceilings"`
	Badge       AlertBadgeObservation    `json:"badge"`
	// Activation is the most recent OS notification activation this host
	// resolved, absent until one arrives. It is read-only state carried on the
	// existing projection; the consumer tracks Sequence rather than the host
	// clearing it on read.
	Activation   *AlertActivation `json:"activation,omitempty"`
	AsOf         string           `json:"as_of"`
	Completeness string           `json:"completeness"`
	Reason       string           `json:"reason,omitempty"`
}
type AlertsAuthority interface {
	ReadLive(context.Context) (AlertsView, error)
	Read(context.Context) (AlertsView, error)
	Apply(context.Context, AlertPreferenceCommand) (AlertApplyReceipt, error)
}
