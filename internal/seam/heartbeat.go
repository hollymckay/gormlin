package seam

import "time"

const HeartbeatScheduleSchema = "gormlin.heartbeat.schedule.v1"
const HeartbeatOccurrenceSchema = "gormlin.heartbeat.occurrence.v1"

type HeartbeatOccurrenceState string

const (
	HeartbeatOccurrencePending  HeartbeatOccurrenceState = "pending"
	HeartbeatOccurrenceEnrolled HeartbeatOccurrenceState = "enrolled"
	HeartbeatOccurrenceHeld     HeartbeatOccurrenceState = "held"
)

type HeartbeatResolution string

const (
	HeartbeatResolutionCompleted        HeartbeatResolution = "completed"
	HeartbeatResolutionHeld             HeartbeatResolution = "held"
	HeartbeatResolutionFailed           HeartbeatResolution = "failed"
	HeartbeatResolutionCancelled        HeartbeatResolution = "cancelled"
	HeartbeatResolutionInterrupted      HeartbeatResolution = "interrupted"
	HeartbeatResolutionOperatorReleased HeartbeatResolution = "operator_released"
)

// HeartbeatSchedule is the durable opt-in cadence for a fixed agent/conversation.
// Binding and RouteModel are optional saved provenance; the shared inbox turn
// resolves the conversation's current provider selection when it runs.
type HeartbeatSchedule struct {
	SchemaVersion   string                 `json:"schema_version"`
	ScheduleID      OpaqueID               `json:"schedule_id"`
	PrincipalID     OpaqueID               `json:"principal_id"`
	Revision        int64                  `json:"revision"`
	StandingAgentID OpaqueID               `json:"standing_agent_id"`
	Destination     ConversationCoordinate `json:"destination"`
	Binding         WorkBindingIntent      `json:"binding,omitzero"`
	RouteModel      *RouteModelCoordinate  `json:"route_model,omitempty"`
	// ExpectedConfigRevision is the configuration revision the host last qualified
	// this schedule against: host-stamped provenance, never sent by a caller.
	ExpectedConfigRevision uint64 `json:"expected_config_revision"`
	IntervalSeconds        int64  `json:"interval_seconds,omitempty"` // exactly one of IntervalSeconds, Cron or Trigger
	Cron                   string `json:"cron,omitempty"`
	// Trigger is the third kind of timing (heartbeat_trigger.go). A trigger
	// schedule's NextDueAt is the zero time ("not due") until a notice fires
	// it, and goes back to zero when it is claimed.
	Trigger *HeartbeatTrigger `json:"trigger,omitempty"`
	// LastFiredAt is when a notice last made this trigger schedule due.
	LastFiredAt time.Time `json:"last_fired_at,omitzero"`
	// LastClaimedAt is when this schedule was last claimed; a trigger's
	// MinGapSeconds is measured from it.
	LastClaimedAt time.Time `json:"last_claimed_at,omitzero"`
	// Listening is a READ-TIME projection the control route fills from the
	// MCP client for a trigger schedule. The store never persists it.
	Listening *MCPResourceSubscriptionState `json:"listening,omitempty"`
	Prompt    Content                       `json:"prompt"`
	Enabled   bool                          `json:"enabled"`
	// PausedBy says why a disabled schedule is disabled: HeartbeatPausedByOperator
	// (an individual pause) or HeartbeatPausedByPauseAll. Resume all re-enables
	// exactly the pause_all ones. Empty when enabled (and on older saved pauses,
	// which Resume all leaves alone).
	PausedBy               HeartbeatPausedBy `json:"paused_by,omitempty"`
	NextDueAt              time.Time         `json:"next_due_at"`
	LastDueSequence        int64             `json:"last_due_sequence"`
	LastOccurrenceID       OpaqueID          `json:"last_occurrence_id,omitempty"`
	LastWakeOriginID       OpaqueID          `json:"last_wake_origin_id,omitempty"`
	LastEnrollmentSequence int64             `json:"last_enrollment_sequence,omitempty"`
	// LastHoldReason, as read, is why the last bad run ended (BadRun.Reason); it
	// stays through later runs until one completes. As saved it is the last
	// occurrence's own reason, which rebuilds that occurrence after a restart.
	LastHoldReason string `json:"last_hold_reason,omitempty"`
	// BadRun is the last run that ended as failed, interrupted or held, kept
	// until a run completes or the operator releases it.
	BadRun *HeartbeatBadRun `json:"bad_run,omitempty"`
	// LastResolution is how the last occurrence was resolved; empty while it is
	// unresolved. It is saved with the schedule so that the last occurrence can
	// be told apart after a restart.
	LastResolution HeartbeatResolution `json:"last_resolution,omitempty"`
	CreatedAt      time.Time           `json:"created_at"`
	UpdatedAt      time.Time           `json:"updated_at"`
}

// HeartbeatBadRun is a schedule's latest run that ended badly, at Since. A
// value is never changed in place: readers share it.
type HeartbeatBadRun struct {
	Since        time.Time           `json:"since"`
	OccurrenceID OpaqueID            `json:"occurrence_id"`
	Resolution   HeartbeatResolution `json:"resolution"`
	Reason       string              `json:"reason"`
}

const (
	HeartbeatPausedByOperator HeartbeatPausedBy = "operator"
	HeartbeatPausedByPauseAll HeartbeatPausedBy = "pause_all"
)

// HeartbeatBulkResult is the reply of pause_all / resume_all: how many
// schedules changed, and which.
type HeartbeatBulkResult struct {
	Changed     int        `json:"changed"`
	ScheduleIDs []OpaqueID `json:"schedule_ids"`
}

// HeartbeatScheduleCreate carries no configuration revision: the host qualifies
// the schedule against the live revision and saves that as its provenance
// (HeartbeatSchedule.ExpectedConfigRevision).
type HeartbeatScheduleCreate struct {
	CommandID       OpaqueID               `json:"command_id"`
	StandingAgentID OpaqueID               `json:"standing_agent_id"`
	Destination     ConversationCoordinate `json:"destination"`
	Binding         WorkBindingIntent      `json:"binding,omitzero"`
	RouteModel      *RouteModelCoordinate  `json:"route_model,omitempty"`
	IntervalSeconds int64                  `json:"interval_seconds,omitempty"` // exactly one of IntervalSeconds, Cron or Trigger
	Cron            string                 `json:"cron,omitempty"`
	Trigger         *HeartbeatTrigger      `json:"trigger,omitempty"`
	Prompt          Content                `json:"prompt"`
	Enabled         bool                   `json:"enabled"`
	FirstDueAt      time.Time              `json:"first_due_at"` // ignored for cron and trigger schedules
}

// HeartbeatScheduleDelete removes the exact schedule in the caller's scope.
type HeartbeatScheduleDelete struct {
	CommandID  OpaqueID `json:"command_id"`
	ScheduleID OpaqueID `json:"schedule_id"`
}

// HeartbeatScheduleUpdate patches one saved schedule: it names the settings its
// caller edited and leaves every other one as saved. A nil field is unchanged;
// Enabled tells an explicit false from an absent one. No timing means the saved
// timing stays, and exactly one nonempty valid timing replaces the whole timing.
// Like Create it carries no configuration revision, and no target or provenance:
// the saved schedule keeps its own target, binding and route.
type HeartbeatScheduleUpdate struct {
	CommandID       OpaqueID          `json:"command_id"`
	ScheduleID      OpaqueID          `json:"schedule_id"`
	IntervalSeconds *int64            `json:"interval_seconds,omitempty"` // exactly one of IntervalSeconds, Cron or Trigger when one is set
	Cron            *string           `json:"cron,omitempty"`
	Trigger         *HeartbeatTrigger `json:"trigger,omitempty"`
	Prompt          *Content          `json:"prompt,omitempty"`
	Enabled         *bool             `json:"enabled,omitempty"`
}

type HeartbeatScheduleClaim struct {
	CommandID               OpaqueID               `json:"command_id"`
	ScheduleID              OpaqueID               `json:"schedule_id"`
	ExpectedRevision        int64                  `json:"expected_revision"`
	Now                     time.Time              `json:"now"`
	CurrentDestination      ConversationCoordinate `json:"current_destination"`
	CurrentBinding          WorkBindingIntent      `json:"current_binding"`
	CurrentRouteModel       *RouteModelCoordinate  `json:"current_route_model,omitempty"`
	QualifiedConfigRevision uint64                 `json:"qualified_config_revision"`
}

type HeartbeatOccurrence struct {
	Execution               *HeartbeatExecutionObservation `json:"execution,omitempty"`
	SchemaVersion           string                         `json:"schema_version"`
	OccurrenceID            OpaqueID                       `json:"occurrence_id"`
	PrincipalID             OpaqueID                       `json:"principal_id"`
	ScheduleID              OpaqueID                       `json:"schedule_id"`
	ScheduleRevision        int64                          `json:"schedule_revision"`
	DueSequence             int64                          `json:"due_sequence"`
	DueAt                   time.Time                      `json:"due_at"`
	Destination             ConversationCoordinate         `json:"destination"`
	Binding                 WorkBindingIntent              `json:"binding,omitzero"`
	RouteModel              *RouteModelCoordinate          `json:"route_model,omitempty"`
	ExpectedConfigRevision  uint64                         `json:"expected_config_revision"`
	QualifiedConfigRevision uint64                         `json:"qualified_config_revision"`
	Prompt                  Content                        `json:"prompt"`
	State                   HeartbeatOccurrenceState       `json:"state"`
	Resolution              HeartbeatResolution            `json:"resolution,omitempty"`
	ResolutionRevision      int64                          `json:"resolution_revision"`
	ResolutionHistory       []HeartbeatResolutionEvent     `json:"resolution_history,omitempty"`
	ResolutionReferenceID   OpaqueID                       `json:"resolution_reference_id,omitempty"`
	HoldReason              string                         `json:"hold_reason,omitempty"`
	WakeOriginID            OpaqueID                       `json:"wake_origin_id,omitempty"`
	EnrollmentSequence      int64                          `json:"enrollment_sequence,omitempty"`
	CreatedAt               time.Time                      `json:"created_at"`
	UpdatedAt               time.Time                      `json:"updated_at"`
}

type HeartbeatClaimResult struct {
	Claimed    bool                 `json:"claimed"`
	Occurrence *HeartbeatOccurrence `json:"occurrence,omitempty"`
}

type HeartbeatOccurrenceResolution struct {
	CommandID    OpaqueID            `json:"command_id"`
	OccurrenceID OpaqueID            `json:"occurrence_id"`
	Resolution   HeartbeatResolution `json:"resolution"`
	ReferenceID  OpaqueID            `json:"reference_id"`
	HoldReason   string              `json:"hold_reason,omitempty"`
}

type HeartbeatResolutionEvent struct {
	Revision    int64               `json:"revision"`
	Resolution  HeartbeatResolution `json:"resolution"`
	ReferenceID OpaqueID            `json:"reference_id"`
	HoldReason  string              `json:"hold_reason,omitempty"`
	CommandID   OpaqueID            `json:"command_id"`
	CreatedAt   time.Time           `json:"created_at"`
}

type HeartbeatSchedulePage struct {
	Schedules  []HeartbeatSchedule `json:"schedules"`
	NextCursor string              `json:"next_cursor,omitempty"`
	HasMore    bool                `json:"has_more"`
}

type HeartbeatOccurrencePage struct {
	Occurrences []HeartbeatOccurrence `json:"occurrences"`
	NextCursor  string                `json:"next_cursor,omitempty"`
	HasMore     bool                  `json:"has_more"`
}
