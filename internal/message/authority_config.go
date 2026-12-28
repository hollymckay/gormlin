package message

import (
	"context"
	"github.com/jeffpierce/gormlin/internal/providerruntime"
	"github.com/jeffpierce/gormlin/internal/seam"
	"github.com/jeffpierce/gormlin/internal/tools"
	"log/slog"
)

// Config is the construction seam for MessageAuthority. WorkspaceRoot is the
// effective boot fallback; accepted operations may pin a different trusted root.
type Config struct {
	WorkspaceRoot             string
	ReadProjectBoundary       func(context.Context, string, seam.OpaqueID) (*seam.ProjectReadBoundary, error)
	Runtime                   *providerruntime.Registry
	ImageObjects              ImageObjectReader
	MediaObjects              GeneratedMediaWriter // model-produced images (generated_media_store.go)
	ReadConfigRevision        func(context.Context) (seam.ConfigRevision, error)
	ReadAdmissionConfig       func(context.Context) (seam.ConfigRevision, seam.GeneralSettings, error)
	CaptureOperatorGrant      func(context.Context, seam.OperatorGrantSnapshot) (*seam.OperatorGrantSnapshot, error)
	RoutePools                RoutePoolSource // named route pools a choice may reference; nil refuses pool choices
	ReadRouteModelChoice      func(context.Context, seam.ConfigRevision, seam.RouteModelIntent) (seam.RouteModelCoordinate, seam.UsageBindingMetadata, *seam.TypedError)
	RecordModelUnavailable    func(context.Context, seam.OpaqueID, seam.RouteModelCoordinate, int, string) error
	RecordModelAccepted       func(context.Context, seam.OpaqueID, seam.RouteModelCoordinate) error
	ExplainMissingBinding     func(context.Context, seam.OpaqueID) *seam.TypedError
	ReadGeneralSettings       func(context.Context) (seam.GeneralSettings, error)
	ReadSkillCatalog          func(context.Context, seam.ConfigRevision) (*seam.SkillCatalog, error)
	ReadConversationWorkspace seam.ConversationWorkspaceReader
	Journal                   seam.DispatchJournal
	UsageStore                seam.UsageWriter
	PolicyParks               bool // enabled by complete host composition
	ReadContextWindow         func(context.Context, seam.OpaqueID, seam.BindingCoordinate, *seam.RouteModelCoordinate) seam.ContextWindowMeasurement
	ReadModelWindow           func(context.Context, seam.RouteModelCoordinate) (*seam.UsageModelWindow, string)
	RequestContextRollover    func(context.Context, seam.ContextRolloverStart) (seam.ContextRollover, error)
	FinishContextRollover     func(context.Context, seam.OpaqueID) ([]seam.ContextRollover, error)
	NativeContextCheckpoints  seam.NativeContextCheckpointStore
	LiveControls              seam.LiveControlStore
	ForegroundJobs            seam.ForegroundCommandJobs
	Jobs                      seam.CommandJobs
	UsageMetadata             map[seam.OpaqueID]seam.UsageBindingMetadata
	Adapters                  map[seam.OpaqueID]seam.ProviderAdapter
	Resolvers                 map[seam.OpaqueID]seam.CredentialResolver
	RecoveryInspectors        map[seam.OpaqueID]seam.ProviderRecoveryInspector
	ManagedRecovery           seam.ManagedRecoveryResolver
	Catalog                   Catalog
	StandingAgents            seam.StandingAgentResolver
	PersonalDatabases         seam.PalacePersonalDatabaseService
	PalaceTurnContext         seam.PalaceTurnContextService
	GoalExecutions            seam.GoalExecutionSnapshotAuthority
	DAGGoalSources            seam.DAGGoalSourceReader
	GoalContinuations         seam.GoalContinuationAuthority
	GoalUsage                 seam.GoalUsageMembershipWriter
	Goals                     seam.GoalAuthority
	OnGoalTerminal            func(context.Context, seam.GoalExecutionSnapshot, seam.SendCommand, seam.BindingCoordinate, seam.WorkBindingIntent, *seam.RouteModelCoordinate, seam.Outcome, *seam.TypedError, bool, seam.OpaqueID) error
	Store                     seam.MessageStore
	Classifier                seam.OutcomeClassifier
	Tools                     *tools.Registry
	SecretInput               seam.SecretInputHandler
	ConfigRevision            seam.ConfigRevision
	ReasoningEffort           string
	MaxTokens                 int64
	Temperature               float64
	Logger                    *slog.Logger
	OnTerminal                func(seam.OpaqueID)
}
