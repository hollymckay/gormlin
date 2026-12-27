package message

import (
	"context"
	"log/slog"
	"maps"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jeffpierce/gormlin/internal/providerruntime"
	"github.com/jeffpierce/gormlin/internal/seam"
	"github.com/jeffpierce/gormlin/internal/tools"
)

// Sink is the caller-supplied downstream for every wire record one Send
// operation produces.
//
// SEAM GAP, reported for the integrator: seam.StreamSink (ports.go:64-70)
// covers only gormlin.message.stream.v1. It has no port for the acceptance,
// result, or error records this package also emits. Rather than edit seam,
// MessageAuthority asks its caller to satisfy this local superset; the
// stream-only half is exactly seam.StreamSink, so any caller that already
// implements the seam port only has to add three methods to become a Sink.
type Sink interface {
	seam.StreamSink

	// Accepted delivers gormlin.message.accepted.v1, emitted synchronously
	// from Send before it returns.
	Accepted(ev seam.Accepted) error
	// Result delivers gormlin.message.result.v1. Emitted exactly once per
	// operation that reaches dispatch, always, regardless of outcome.
	Result(ev seam.Result) error
	// Error delivers gormlin.message.error.v1 for every non-completed
	// outcome, dispatched or not.
	Error(ev seam.ErrorEvent) error
}

// Catalog resolves a model_binding_id to its full coordinate: account, route,
// vendor model, and execution mode.
//
// SEAM GAP, reported for the integrator: seam.ProviderAdapter exposes only
// BindingID() (ports.go:29), which names a binding but does not carry its
// catalog row. MessageAuthority needs the full seam.BindingCoordinate to fill
// selected_binding (an accepted-event field) and to detect
// ERR-MODEL-SELECTION-HOLD (a null vendor_model_id). Until the catalog leaf
// exists and seam gains a port for it, the caller supplies this map directly;
// it is intentionally the simplest shape (a static lookup), not a full
// interface, because there is no other catalog behavior to abstract yet.
type Catalog map[seam.OpaqueID]seam.BindingCoordinate

// Authority is MessageAuthority: the owner of the eight-step operation
// lifecycle.
//
// Concurrency: mu guards the FIFO, inFlight, lastObserved, and counts — the
// mutable host state Diagnostic and Cancel read without touching a provider
// worker. Each accepted job owns its receipt/result writes; Cancel and
// Diagnostic never call an adapter or the store directly.
type Authority struct {
	imageNoticeMu sync.Mutex
	// imageOmissionLogged holds the conversations whose left-out images this
	// run already wrote to the log file (image_replay_report.go).
	imageOmissionLogged sync.Map
	// imageReplayRefused holds the accounts whose provider refused an earlier
	// generated image sent back as a replayed item (image_replay_rejection.go).
	imageReplayRefused       sync.Map
	generatedUnreadRecord    generatedUnreadRecord // image_generated_unread_record.go
	workspaceRoot            string
	readProjectBoundary      func(context.Context, string, seam.OpaqueID) (*seam.ProjectReadBoundary, error)
	live                     *liveControlOwner
	runtime                  *providerruntime.Registry
	imageObjects             ImageObjectReader
	mediaObjects             GeneratedMediaWriter
	readConfigRevision       func(context.Context) (seam.ConfigRevision, error)
	readAdmissionConfig      func(context.Context) (seam.ConfigRevision, seam.GeneralSettings, error)
	readDelegatedGrant       func(context.Context, seam.SendCommand) (*seam.OperatorGrantSnapshot, bool, error)
	captureOperatorGrant     func(context.Context, seam.OperatorGrantSnapshot) (*seam.OperatorGrantSnapshot, error)
	checkOperatorGrant       func(context.Context, *seam.OperatorGrantSnapshot) error
	routePools               RoutePoolSource
	readRouteModelChoice     func(context.Context, seam.ConfigRevision, seam.RouteModelIntent) (seam.RouteModelCoordinate, seam.UsageBindingMetadata, *seam.TypedError)
	recordModelUnavailable   func(context.Context, seam.OpaqueID, seam.RouteModelCoordinate, int, string) error
	recordModelAccepted      func(context.Context, seam.OpaqueID, seam.RouteModelCoordinate) error
	explainMissingBinding    func(context.Context, seam.OpaqueID) *seam.TypedError
	readGeneralSettings      func(context.Context) (seam.GeneralSettings, error)
	readSkillCatalog         func(context.Context, seam.ConfigRevision) (*seam.SkillCatalog, error)
	workspaceReader          seam.ConversationWorkspaceReader
	journal                  seam.DispatchJournal
	usageStore               seam.UsageWriter
	usageRetention           *nativeUsageRetention
	policyParks              bool
	readContextWindow        func(context.Context, seam.OpaqueID, seam.BindingCoordinate, *seam.RouteModelCoordinate) seam.ContextWindowMeasurement
	readModelWindow          func(context.Context, seam.RouteModelCoordinate) (*seam.UsageModelWindow, string)
	requestContextRollover   func(context.Context, seam.ContextRolloverStart) (seam.ContextRollover, error)
	finishContextRollover    func(context.Context, seam.OpaqueID) ([]seam.ContextRollover, error)
	nativeContextCheckpoints seam.NativeContextCheckpointStore
	usageMetadata            map[seam.OpaqueID]seam.UsageBindingMetadata
	adapters                 map[seam.OpaqueID]seam.ProviderAdapter
	resolvers                map[seam.OpaqueID]seam.CredentialResolver
	catalog                  Catalog
	store                    seam.MessageStore
	classifier               seam.OutcomeClassifier
	recoveryInspectors       map[seam.OpaqueID]seam.ProviderRecoveryInspector
	managedRecovery          seam.ManagedRecoveryResolver
	standingAgents           seam.StandingAgentResolver
	personalDatabases        seam.PalacePersonalDatabaseService
	palaceTurnContext        seam.PalaceTurnContextService
	goalExecutions           seam.GoalExecutionSnapshotAuthority
	dagGoalSources           seam.DAGGoalSourceReader
	steersNow                map[seam.OpaqueID]seam.LiveControlCommand
	goalContinuations        seam.GoalContinuationAuthority
	goalUsage                seam.GoalUsageMembershipWriter
	goals                    seam.GoalAuthority
	goalHolds                goalHoldState // inbox_goal_hold.go
	onGoalTerminal           func(context.Context, seam.GoalExecutionSnapshot, seam.SendCommand, seam.BindingCoordinate, seam.WorkBindingIntent, *seam.RouteModelCoordinate, seam.Outcome, *seam.TypedError, bool, seam.OpaqueID) error
	recoveryReservations     map[seam.OpaqueID]bool

	parkedWaits     int
	queuedCount     int
	cmdQueue        []*dispatchJob
	cmdWake         chan struct{}
	stopCh          chan struct{}
	configRevision  seam.ConfigRevision
	generalSettings seam.GeneralSettings
	onTerminal      func(seam.OpaqueID)
	// toolRegistry is set once at construction and never mutated; dispatch
	// workers are its readers, so no lock guards it.
	toolRegistry *tools.Registry
	secretInput  seam.SecretInputHandler
	requestPacer *providerPacer

	log *slog.Logger

	mu                sync.Mutex
	stopOnce          sync.Once
	workerWG          sync.WaitGroup
	activeWG          sync.WaitGroup
	admissionWG       sync.WaitGroup
	closing           bool
	retiring          bool
	closeAttempt      *CloseAttempt
	pendingExecutions int
	inFlight          map[seam.OpaqueID]*opState
	// stateSink carries the pushed work-state topics (activity_push.go).
	stateSink         atomic.Pointer[stateSinkBox]
	poolOwnerRevision uint64 // guarded by mu; increments on every in-flight ownership transition
	lastObserved      *seam.OperationSummary
	counts            map[seam.Outcome]int
	inboxPumps        map[seam.OpaqueID]bool
	inboxRerun        map[seam.OpaqueID]bool
	inboxOwners       map[seam.OpaqueID]seam.AttachmentCoordinate
	// controlledContinuations records what the host decided about each
	// compaction command, so a later pass that finishes the same command again
	// never starts a second turn and a stopped turn never gets one
	// (context_continuation_claim.go).
	controlledContinuations map[seam.OpaqueID]controlledContinuation
	// inboxTurnWaited marks a conversation whose queued input waited on its
	// running turn; the next inbox start reads it as a turn_end delivery.
	inboxTurnWaited map[seam.OpaqueID]bool
	inboxSteers     map[seam.OpaqueID]*inboxSteerState // by conversation; inbox_child_results.go
}

// New starts the FIFO admission scheduler. Call Close to stop it.
func New(cfg Config) *Authority {
	logger := cfg.Logger
	if logger == nil {
		logger = slog.Default()
	}
	temperature := cfg.Temperature
	if cfg.ReadGeneralSettings == nil && temperature == 0 {
		temperature = 1
	}
	var readDelegatedGrant func(context.Context, seam.SendCommand) (*seam.OperatorGrantSnapshot, bool, error)
	if cfg.CaptureOperatorGrant != nil {
		if owner, ok := cfg.Store.(interface {
			ReadDelegatedConversationGrant(context.Context, seam.OpaqueID) (*seam.OperatorGrantSnapshot, bool, error)
		}); ok {
			readDelegatedGrant = func(ctx context.Context, cmd seam.SendCommand) (*seam.OperatorGrantSnapshot, bool, error) {
				return owner.ReadDelegatedConversationGrant(ctx, cmd.ConversationID)
			}
		} else {
			readDelegatedGrant = unavailableDelegatedGrantReader
		}
	}
	a := &Authority{
		readDelegatedGrant:       readDelegatedGrant,
		workspaceRoot:            cfg.WorkspaceRoot,
		readProjectBoundary:      cfg.ReadProjectBoundary,
		live:                     newLiveControlOwner(cfg.LiveControls, cfg.ForegroundJobs, cfg.Jobs),
		runtime:                  cfg.Runtime,
		imageObjects:             cfg.ImageObjects,
		mediaObjects:             cfg.MediaObjects,
		readConfigRevision:       cfg.ReadConfigRevision,
		readAdmissionConfig:      cfg.ReadAdmissionConfig,
		captureOperatorGrant:     cfg.CaptureOperatorGrant,
		checkOperatorGrant:       cfg.CheckOperatorGrant,
		readRouteModelChoice:     cfg.ReadRouteModelChoice,
		routePools:               cfg.RoutePools,
		recordModelUnavailable:   cfg.RecordModelUnavailable,
		recordModelAccepted:      cfg.RecordModelAccepted,
		explainMissingBinding:    cfg.ExplainMissingBinding,
		readGeneralSettings:      cfg.ReadGeneralSettings,
		readSkillCatalog:         cfg.ReadSkillCatalog,
		workspaceReader:          cfg.ReadConversationWorkspace,
		journal:                  cfg.Journal,
		usageStore:               cfg.UsageStore,
		usageRetention:           newNativeUsageRetention(cfg.UsageStore),
		policyParks:              cfg.PolicyParks,
		readContextWindow:        cfg.ReadContextWindow,
		readModelWindow:          cfg.ReadModelWindow,
		requestContextRollover:   cfg.RequestContextRollover,
		finishContextRollover:    cfg.FinishContextRollover,
		nativeContextCheckpoints: cfg.NativeContextCheckpoints,
		usageMetadata:            maps.Clone(cfg.UsageMetadata),
		adapters:                 maps.Clone(cfg.Adapters),
		resolvers:                maps.Clone(cfg.Resolvers),
		catalog:                  maps.Clone(cfg.Catalog),
		store:                    cfg.Store,
		classifier:               cfg.Classifier,
		recoveryInspectors:       maps.Clone(cfg.RecoveryInspectors),
		managedRecovery:          cfg.ManagedRecovery,
		toolRegistry:             cfg.Tools,
		secretInput:              cfg.SecretInput,
		requestPacer:             newProviderPacer(250 * time.Millisecond),
		standingAgents:           cfg.StandingAgents,
		personalDatabases:        cfg.PersonalDatabases,
		palaceTurnContext:        cfg.PalaceTurnContext,
		goalExecutions:           cfg.GoalExecutions,
		dagGoalSources:           cfg.DAGGoalSources,
		goalContinuations:        cfg.GoalContinuations,
		goalUsage:                cfg.GoalUsage,
		goals:                    cfg.Goals,
		onGoalTerminal:           cfg.OnGoalTerminal,
		cmdWake:                  make(chan struct{}, 1),
		stopCh:                   make(chan struct{}),
		configRevision:           cfg.ConfigRevision,
		// Static settings (no config reader wired) seed the Access default
		// explicitly, as config.Defaults does; production always wires a reader.
		generalSettings: seam.GeneralSettings{DefaultPermissionTier: seam.PermissionTierFull, MaxTokens: cfg.MaxTokens, ThinkingLevel: cfg.ReasoningEffort, Temperature: temperature},
		onTerminal:      cfg.OnTerminal,
		log:             logger,
		inFlight:        make(map[seam.OpaqueID]*opState),
		counts:          make(map[seam.Outcome]int),
	}
	a.workerWG.Add(1)
	go a.dispatchLoop()
	return a
}

// Close stops admission, requests shutdown cancellation and waits for workers.
// Repeated Close calls are safe.
func (a *Authority) Close() {
	a.mu.Lock()
	a.closing = true
	a.retiring = true
	a.mu.Unlock()
	a.admissionWG.Wait()
	a.requestShutdownCancellation()
	a.releasePendingWorkOnShutdown()
	a.stopOnce.Do(func() { close(a.stopCh) })
	a.workerWG.Wait()
	a.activeWG.Wait()
	if a.live != nil {
		a.live.controlWG.Wait()
	}
}

// Counts returns per-outcome terminal counters.
func (a *Authority) Counts() map[seam.Outcome]int {
	a.mu.Lock()
	defer a.mu.Unlock()
	out := make(map[seam.Outcome]int, len(a.counts))
	for k, v := range a.counts {
		out[k] = v
	}
	return out
}

func (a *Authority) logWith(operationID, traceID seam.OpaqueID) *slog.Logger {
	return a.log.With(seam.LogKeyModule, string(seam.ModuleMessage),
		seam.LogKeyOperationID, string(operationID), seam.LogKeyTraceID, string(traceID))
}
