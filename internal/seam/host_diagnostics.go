package seam

import (
	"context"
	"time"
)

const SchemaHostDiagnostics = "gormlin.diagnostic.host.v1"

type HostDiagnosticsSection string

const (
	DiagnosticsSession    HostDiagnosticsSection = "session"
	DiagnosticsBuild      HostDiagnosticsSection = "build"
	DiagnosticsMetrics    HostDiagnosticsSection = "metrics"
	DiagnosticsComponents HostDiagnosticsSection = "components"
	DiagnosticsHostTasks  HostDiagnosticsSection = "host_tasks"
	DiagnosticsToolFaces  HostDiagnosticsSection = "tool_faces"
	// DiagnosticsStorage is the store footprint and backups; DiagnosticsConfigFile is the outcome of the latest
	// watched gormlin.json edit.
	DiagnosticsStorage    HostDiagnosticsSection = "storage"
	DiagnosticsConfigFile HostDiagnosticsSection = "config_file"
)

// HostDiagnosticsRequest is the sole diagnostics query. Limit distinguishes
// omitted (default 200) from explicit zero (counts only).
type HostDiagnosticsRequest struct {
	Sections            []HostDiagnosticsSection `json:"sections,omitempty"`
	AfterSeq            int64                    `json:"after_seq,omitempty"`
	Limit               *int                     `json:"limit,omitempty"`
	CountErrorsAfterSeq *int64                   `json:"count_errors_after_seq,omitempty"`
}

type HostDiagnosticEntry struct {
	// Seq is absent for imported previous-session rows because the historical
	// JSON log did not persist the in-memory ring sequence.
	Seq             *int64            `json:"seq,omitempty"`
	Time            time.Time         `json:"time"`
	Level           string            `json:"level"`
	Module          string            `json:"module"`
	Message         string            `json:"message"`
	OperationID     string            `json:"operation_id,omitempty"`
	TraceID         string            `json:"trace_id,omitempty"`
	ErrorType       string            `json:"error_type,omitempty"`
	Cause           string            `json:"cause,omitempty"`
	Attrs           map[string]string `json:"attrs"`
	PersonCan       string            `json:"person_can"`
	PreviousSession bool              `json:"previous_session"`
}

type HostRecentDiagnostics struct {
	Entries        []HostDiagnosticEntry  `json:"entries"`
	NewestSeq      int64                  `json:"newest_seq"`
	NewestErrorSeq int64                  `json:"newest_error_seq"`
	ErrorsAfter    int                    `json:"errors_after"`
	RolledOff      uint64                 `json:"rolled_off"`
	Capacity       int                    `json:"capacity"`
	LogPath        string                 `json:"log_path"`
	Logging        HostLoggingDiagnostics `json:"logging"`
}

type HostLoggingDiagnostics struct {
	DesiredFormat                string `json:"desired_format"`
	DesiredPath                  string `json:"desired_path"`
	DesiredRetentionBudgetBytes  int64  `json:"desired_retention_budget_bytes"`
	ObservedFormat               string `json:"observed_format"`
	ObservedPath                 string `json:"observed_path"`
	ObservedRetentionBudgetBytes int64  `json:"observed_retention_budget_bytes"`
	ObservedRetentionAgeDays     int64  `json:"observed_retention_age_days"`
	RetainedCompressedBytes      int64  `json:"retained_compressed_bytes"`
	RetentionKeepingSeconds      int64  `json:"retention_keeping_seconds"`
	RetentionError               string `json:"retention_error,omitempty"`
	RuntimeError                 string `json:"runtime_error,omitempty"`
	EvidenceLoss                 string `json:"evidence_loss,omitempty"`
	ConsumerError                string `json:"consumer_error,omitempty"`
	ConfigurationRevision        uint64 `json:"configuration_revision"`
}

type HostDiagnosticSectionError struct {
	Code            string          `json:"code"`
	Message         string          `json:"message"`
	UnderlyingCause UnderlyingCause `json:"underlying_cause"`
}

// BuildIdentity is the value-only build and host identity projection used by
// the canonical host.v1 diagnostics query. Empty values remain unknown.
type BuildIdentity struct {
	Version         string            `json:"version"`
	Commit          string            `json:"commit"`
	BuildTime       string            `json:"build_time"`
	GoVersion       string            `json:"go_version"`
	CEFBuild        string            `json:"cef_build"`
	ChromiumVersion string            `json:"chromium_version"`
	OS              string            `json:"os"`
	Arch            string            `json:"arch"`
	OSVersion       string            `json:"os_version"`
	Executable      string            `json:"executable"`
	CEFDir          string            `json:"cef_dir"`
	DataRoot        string            `json:"data_root"`
	DataRootSource  string            `json:"data_root_source"`
	LogDir          string            `json:"log_dir"`
	Unavailable     map[string]string `json:"unavailable,omitempty"`
}

// HostDiagnosticsReply is the one host.v1 reply. Each section is a named,
// typed struct present only when it was requested and read successfully; a
// section whose owner is missing or failed is named in SectionErrors instead,
// so no section is ever a union of a value and an error.
type HostDiagnosticsReply struct {
	CapturedAt time.Time             `json:"captured_at"`
	SessionID  string                `json:"session_id"`
	Recent     HostRecentDiagnostics `json:"recent"`

	Session    *HostSessionDiagnostics    `json:"session,omitempty"`
	Build      *BuildIdentity             `json:"build,omitempty"`
	Metrics    *HostMetricsDiagnostics    `json:"metrics,omitempty"`
	Components *HostComponentsDiagnostics `json:"components,omitempty"`
	HostTasks  *HostTasksDiagnostics      `json:"host_tasks,omitempty"`
	ToolFaces  *HostToolFacesDiagnostics  `json:"tool_faces,omitempty"`
	// Storage is the data root, each home's path and state on disk, and the in-process journal frame count.
	Storage *HostStorageDiagnostics `json:"storage,omitempty"`
	// ConfigFile is the outcome of the latest watched gormlin.json edit.
	ConfigFile    *HostConfigFileDiagnostics                            `json:"config_file,omitempty"`
	SectionErrors map[HostDiagnosticsSection]HostDiagnosticSectionError `json:"section_errors,omitempty"`
}

type HostDiagnostics interface {
	ReadHostDiagnostics(context.Context, HostDiagnosticsRequest) (HostDiagnosticsReply, error)
}

// AddSectionError records that one requested section could not be produced.
func (r *HostDiagnosticsReply) AddSectionError(name HostDiagnosticsSection, failure HostDiagnosticSectionError) {
	if r.SectionErrors == nil {
		r.SectionErrors = make(map[HostDiagnosticsSection]HostDiagnosticSectionError)
	}
	r.SectionErrors[name] = failure
}
