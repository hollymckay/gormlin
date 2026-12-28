package seam

import (
	"context"
	"time"
)

const OnboardingLocalModelsSchema = "gormlin.onboarding.local-models.v1"

// LocalModelAction names what a local-model request asks for. The queries are
// read and read_setup; the commands are pull, cancel and install_and_pull_embedding.
type LocalModelAction string

const (
	LocalModelActionRead                  LocalModelAction = "read"
	LocalModelActionReadSetup             LocalModelAction = "read_setup"
	LocalModelActionListSetupJobs         LocalModelAction = "list_setup_jobs"
	LocalModelActionPull                  LocalModelAction = "pull"
	LocalModelActionCancel                LocalModelAction = "cancel"
	LocalModelActionCancelSetup           LocalModelAction = "cancel_setup"
	LocalModelActionAcknowledgeSetup      LocalModelAction = "acknowledge_setup_outcome"
	LocalModelActionRetrySetupPersistence LocalModelAction = "retry_setup_persistence"
	LocalModelActionRecoverSetupProcess   LocalModelAction = "recover_setup_process"
	LocalModelActionCheckOwnedCleanup     LocalModelAction = "check_owned_process_cleanup"
	LocalModelActionEmbeddingSetup        LocalModelAction = "install_and_pull_embedding"
)

// LocalModelQuery is the page's read request. read_setup takes no binding.
type LocalModelQuery struct {
	Action         LocalModelAction `json:"action"`
	OperationID    string           `json:"operation_id,omitempty"`
	ModelBindingID string           `json:"model_binding_id,omitempty"`
	Cursor         string           `json:"cursor,omitempty"`
	Limit          int              `json:"limit,omitempty"`
}

// LocalModelCommand is the page's pull, cancel or embedding-setup command. Pull
// needs command_id and model; cancel needs operation_id; embedding setup takes
// command_id only.
type LocalModelCommand struct {
	Action          LocalModelAction `json:"action"`
	CommandID       string           `json:"command_id,omitempty"`
	OperationID     string           `json:"operation_id,omitempty"`
	ModelBindingID  string           `json:"model_binding_id,omitempty"`
	Model           string           `json:"model,omitempty"`
	SetupAction     string           `json:"setup_action,omitempty"`
	JobID           string           `json:"job_id,omitempty"`
	ExpectedVersion string           `json:"expected_version,omitempty"`
	ResourceID      string           `json:"resource_id,omitempty"`
}

// LocalModelSetupResource exposes only an opaque setup resource and the
// owner's recovery qualification; native identities and paths remain private.
type LocalModelSetupResource struct {
	ResourceID                string `json:"resource_id"`
	Kind                      string `json:"kind"`
	State                     string `json:"state"`
	RecoveryAvailable         bool   `json:"recovery_available"`
	RecoveryState             string `json:"recovery_state,omitempty"`
	RecoveryUnavailableReason string `json:"recovery_unavailable_reason,omitempty"`
	CleanupCheckAvailable     bool   `json:"cleanup_check_available"`
	CleanupCheckState         string `json:"cleanup_check_state,omitempty"`
	CleanupCheckRootExited    bool   `json:"cleanup_check_root_exited"`
	CleanupCheckGroupEmpty    bool   `json:"cleanup_check_group_empty"`
}

// LocalModelSetupJob is the operator-safe retained setup projection.
type LocalModelSetupJob struct {
	JobID               string                    `json:"job_id"`
	OperationID         string                    `json:"operation_id"`
	Operation           LocalModelOperation       `json:"operation"`
	SetupAction         string                    `json:"setup_action"`
	ApprovedConsent     LocalModelSetupConsent    `json:"approved_consent"`
	JobState            string                    `json:"job_state"`
	EffectPhase         string                    `json:"effect_phase"`
	EffectState         string                    `json:"effect_state"`
	EffectAcknowledged  bool                      `json:"effect_acknowledged"`
	CleanupUnconfirmed  bool                      `json:"cleanup_unconfirmed"`
	PersistenceInFlight bool                      `json:"persistence_in_flight"`
	BlocksCurrentAction *bool                     `json:"blocks_current_action"`
	CancelRequested     bool                      `json:"cancel_requested"`
	CreatedAt           time.Time                 `json:"created_at"`
	UpdatedAt           time.Time                 `json:"updated_at"`
	Archived            bool                      `json:"archived"`
	Version             string                    `json:"version"`
	Resources           []LocalModelSetupResource `json:"resources"`
}

type LocalModelSetupJobsPage struct {
	SchemaVersion       string               `json:"schema_version"`
	Jobs                []LocalModelSetupJob `json:"jobs"`
	NextCursor          string               `json:"next_cursor,omitempty"`
	TotalExact          bool                 `json:"total_exact"`
	ConfigurationError  string               `json:"configuration_error,omitempty"`
	SetupReleasePending bool                 `json:"setup_release_pending"`
}

// LocalModel is the redacted, host-observed Ollama inventory shape. Remote
// fields are retained so the UI cannot mistake a routed model for a local one.
type LocalModel struct {
	ID          string `json:"id"`
	Digest      string `json:"digest,omitempty"`
	RemoteModel string `json:"remote_model,omitempty"`
	RemoteHost  string `json:"remote_host,omitempty"`
}

// LocalModelOperationKind says which local-model work an operation is.
type LocalModelOperationKind string

const (
	LocalModelPull           LocalModelOperationKind = "pull"
	LocalModelEmbeddingSetup LocalModelOperationKind = "embedding_setup"
)

// LocalModelOperationStatus is an operation's lifecycle state.
type LocalModelOperationStatus string

const (
	LocalModelQueued      LocalModelOperationStatus = "queued"
	LocalModelRunning     LocalModelOperationStatus = "running"
	LocalModelSucceeded   LocalModelOperationStatus = "succeeded"
	LocalModelFailed      LocalModelOperationStatus = "failed"
	LocalModelCancelled   LocalModelOperationStatus = "cancelled"
	LocalModelInterrupted LocalModelOperationStatus = "interrupted"
)

// LocalModelPlatform is the host platform the setup plan was made for.
type LocalModelPlatform string

const (
	LocalPlatformDarwin      LocalModelPlatform = "darwin"
	LocalPlatformWindows     LocalModelPlatform = "windows"
	LocalPlatformLinux       LocalModelPlatform = "linux"
	LocalPlatformUnsupported LocalModelPlatform = "unsupported"
)

// LocalModelEndpointScope says whether the configured endpoint is this machine.
type LocalModelEndpointScope string

const (
	LocalEndpointLocal    LocalModelEndpointScope = "local"
	LocalEndpointExternal LocalModelEndpointScope = "external"
	LocalEndpointInvalid  LocalModelEndpointScope = "invalid"
)

// LocalModelInstallState is the Ollama install state on this machine.
type LocalModelInstallState string

const (
	LocalInstallInstalled     LocalModelInstallState = "installed"
	LocalInstallMissing       LocalModelInstallState = "missing"
	LocalInstallIncomplete    LocalModelInstallState = "incomplete"
	LocalInstallUnavailable   LocalModelInstallState = "unavailable"
	LocalInstallNotApplicable LocalModelInstallState = "not_applicable"
	LocalInstallUnsupported   LocalModelInstallState = "unsupported"
)

// LocalModelDaemonState is whether the Ollama daemon answered.
type LocalModelDaemonState string

const (
	LocalDaemonReachable   LocalModelDaemonState = "reachable"
	LocalDaemonUnreachable LocalModelDaemonState = "unreachable"
	LocalDaemonPending     LocalModelDaemonState = "pending"
)

// LocalModelEmbeddingState is whether the configured embedding model is present.
type LocalModelEmbeddingState string

const (
	LocalEmbeddingPresent     LocalModelEmbeddingState = "present"
	LocalEmbeddingMissing     LocalModelEmbeddingState = "missing"
	LocalEmbeddingPending     LocalModelEmbeddingState = "pending"
	LocalEmbeddingUnavailable LocalModelEmbeddingState = "unavailable"
	LocalEmbeddingRemote      LocalModelEmbeddingState = "remote"
)

type LocalModelOperation struct {
	OperationID    string                    `json:"operation_id"`
	Kind           LocalModelOperationKind   `json:"kind,omitempty"`
	Stage          string                    `json:"stage,omitempty"`
	ModelBindingID string                    `json:"model_binding_id,omitempty"`
	Model          string                    `json:"model"`
	Status         LocalModelOperationStatus `json:"status"`
	Completed      int64                     `json:"completed"`
	Total          int64                     `json:"total"`
	Digest         string                    `json:"digest,omitempty"`
	Cause          string                    `json:"cause,omitempty"`
	Endpoint       string                    `json:"endpoint"`
	ConfigRevision uint64                    `json:"config_revision"`
	ObservedAt     string                    `json:"observed_at"`
}

type LocalModelSnapshot struct {
	SchemaVersion       string                `json:"schema_version"`
	ConfigRevision      uint64                `json:"config_revision"`
	Endpoint            string                `json:"endpoint"`
	ModelBindingID      string                `json:"model_binding_id,omitempty"`
	InventoryObserved   bool                  `json:"inventory_observed"`
	ObservedAt          string                `json:"observed_at,omitempty"`
	InventoryError      string                `json:"inventory_error,omitempty"`
	ConfigurationError  string                `json:"configuration_error,omitempty"`
	OperationError      string                `json:"operation_error,omitempty"`
	SetupState          *LocalModelSetupState `json:"setup_state,omitempty"`
	Models              []LocalModel          `json:"models"`
	Operation           *LocalModelOperation  `json:"operation,omitempty"`
	SetupReleasePending bool                  `json:"setup_release_pending"`
}

// LocalModelSetupState describes host-observed install, daemon, and embedding
// state. UI warnings come from the host's fixed per-OS plan, never navigator data.
type LocalModelSetupState struct {
	Platform         LocalModelPlatform       `json:"platform"`
	EndpointScope    LocalModelEndpointScope  `json:"endpoint_scope"`
	InstallState     LocalModelInstallState   `json:"install_state"`
	DaemonState      LocalModelDaemonState    `json:"daemon_state"`
	EmbeddingState   LocalModelEmbeddingState `json:"embedding_state"`
	ConfiguredModel  string                   `json:"configured_model"`
	Digest           string                   `json:"digest,omitempty"`
	Cause            string                   `json:"cause,omitempty"`
	MinimumOS        string                   `json:"minimum_os,omitempty"`
	InstallAvailable bool                     `json:"install_available"`
	InstallEffects   []string                 `json:"install_effects"`
	InstallPlace     string                   `json:"install_place,omitempty"`
	AppPath          string                   `json:"-"`
}

// LocalModelConfig reads the one canonical host configuration authority used
// by both Admin and onboarding. The endpoint is never accepted from a page.
type LocalModelConfig func(context.Context) (revision uint64, endpoint string, err error)

// LocalModelEmbeddingConfig reads the exact host-configured endpoint and model.
type LocalModelEmbeddingConfig func(context.Context) (revision uint64, endpoint, model string, err error)

// LocalModelTargetReader resolves an exact activated local-only provider
// binding. It never accepts an endpoint or model from the page.
type LocalModelTargetReader func(context.Context, string) (revision uint64, endpoint string, model string, err error)

// LocalModelSetupConsent records one setup: Action is what the operator
// clicked; ConfigRevision, Endpoint and Model are the target the host resolved
// from its embedding configuration when the click arrived. The running setup
// compares them with configuration as it goes.
type LocalModelSetupConsent struct {
	Action         string `json:"action"`
	ConfigRevision uint64 `json:"config_revision"`
	Endpoint       string `json:"endpoint"`
	Model          string `json:"model"`
}

type OnboardingLocalModels interface {
	Read(context.Context, string, string) (LocalModelSnapshot, error)
	ReadSetup(context.Context, string) (LocalModelSnapshot, error)
	StartPull(context.Context, string, string, string) (LocalModelSnapshot, error)
	StartEmbeddingSetup(context.Context, string, LocalModelSetupConsent) (LocalModelSnapshot, error)
	Cancel(context.Context, string) (LocalModelSnapshot, error)
	Close()
}

// OnboardingEmbeddingSetupOwner qualifies durable setup operations with the
// trusted operator attached to the host endpoint, never with a wire field.
type OnboardingEmbeddingSetupOwner interface {
	ReadSetupForPrincipal(context.Context, OpaqueID, string) (LocalModelSnapshot, error)
	StartEmbeddingSetupForPrincipal(context.Context, OpaqueID, string, LocalModelSetupConsent) (LocalModelSnapshot, error)
	CancelSetupForPrincipal(context.Context, OpaqueID, string) (LocalModelSnapshot, error)
	ListSetupJobsForPrincipal(context.Context, OpaqueID, string, int) (LocalModelSetupJobsPage, error)
	AcknowledgeSetupJob(context.Context, OpaqueID, string, string) (LocalModelSetupJob, error)
	RetrySetupPersistence(context.Context, OpaqueID, string, string) (LocalModelSetupJob, error)
	RecoverSetupProcess(context.Context, OpaqueID, string, string, string, string) (LocalModelSetupJob, error)
	CheckOwnedProcessCleanup(context.Context, OpaqueID, string, string, string) (LocalModelSetupJob, error)
}
