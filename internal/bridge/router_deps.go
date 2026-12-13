package bridge

// router_deps.go — named split of router.go at the DECLARATION boundary, for
// the 300-line file limit, the same way router_routes.go split it at the
// schema-dispatch boundary. router.go stood at 307 lines once the Claude Code
// setup callbacks joined Deps, of which this declaration was 142.
//
// router.go keeps Attach, PostReady, handle and the three routes it implements
// inline (send, cancel, snapshot); this file is the dependency contract those
// consume, and nothing else. No behaviour change: every field below is the same
// field, with the same type, the same name and the same comment, and every one is
// read-only after Attach returns — Router mutates none of them.

import (
	"context"
	"log/slog"

	"github.com/jeffpierce/gormlin/internal/askuser"
	"github.com/jeffpierce/gormlin/internal/computeruse"
	"github.com/jeffpierce/gormlin/internal/plan"
	"github.com/jeffpierce/gormlin/internal/seam"
)

// Deps is everything Attach needs to wire routing. Every field is read-only
// after Attach returns; Router does not mutate any of them.
type Deps struct {
	AskUser        *askuser.Service
	Permissions    PermissionGrants
	Containers     ContainerRuntime
	DefaultBrowser DefaultBrowser
	WebMCP         seam.WebMCPOperator
	Plan           *plan.Service
	ComputerUse    *computeruse.Service
	MCPGateway     seam.MCPGateway
	MS365          seam.MS365Gateway
	CodexInstall   seam.CodexInstaller
	LiveControls   seam.LiveWorkerControl
	StartupDAG     func() seam.DAGControl
	DAG            seam.DAGControl
	DAGLogs        seam.DAGLogExporter
	DAGHolds       seam.DAGHoldControl
	Jobs           seam.CommandJobs
	JobFiles       JobFileLifecycle // archive, unarchive, delete of job files (route_job_files.go)
	ImageImport    ImageImportHandler
	Config         seam.ConfigControl
	// StartupRecoveryStop resolves the current message owner before full Ready.
	StartupRecoveryStop func() seam.RecoveryStopAuthority
	// Storage and StorageSweeper serve Admin > Storage (route_storage.go). A nil sweeper is valid: the
	// route then says plainly that cleanup is not running; settings still read and save.
	Storage                    seam.StorageSettingsControl
	StorageSweeper             seam.StorageSweeper
	RequestTargets             seam.RequestTargetsReader
	ProviderAdmin              seam.ProviderAdminReader
	AccountAdmin               seam.ProviderAccountAdmin
	AccountSignIn              seam.ProviderAccountSignInLauncher
	RouteEnrollmentAdmin       seam.ProviderRouteEnrollmentAdmin
	ModelDiscovery             ModelDiscovery
	Policy                     seam.RequestPolicyReader
	TimePolicy                 seam.TimePolicyReader
	MoneyPolicy                seam.MoneyPolicyReader
	PolicyParks                seam.PolicyParkReader
	PolicyParkRulings          seam.PolicyParkRulingAuthority
	Orphans                    seam.OrphanRecovery
	Conversations              seam.ConversationCatalogStore
	AgentLifecycle             seam.StandingAgentLifecycle // retire and restore standing agents (route_agent_lifecycle.go)
	ConversationPreferences    seam.ConversationAgentPreferenceReader
	GlobalWork                 seam.GlobalWorkReader
	WorkerRoster               seam.WorkerRosterReader
	WorkerRosterStop           seam.WorkerRosterStopper
	ContextCheckpointStatus    seam.ContextCheckpointStatusReader
	NativeContextStatus        seam.NativeContextCheckpointStatusReader
	ContextRollovers           seam.ContextRolloverStore
	Journal                    seam.DispatchJournal
	Endpoint                   *seam.SurfaceEndpoint
	Authority                  Authority
	HostDiagnostics            seam.HostDiagnostics
	Store                      seam.MessageStore
	Usage                      seam.UsageReader
	UsageHistory               seam.UsageHistoryReader
	Valuation                  seam.UsageValuator
	Pricing                    seam.PricingAuthority
	Billing                    seam.BillingReader
	SubscriptionComparison     seam.SubscriptionPeriodComparisonAuthority
	ChildResultNavigation      seam.ChildResultNavigationReader
	ChildResultObservations    seam.ChildResultObservationReader
	ChildResultCaptureRefusals seam.ChildResultCaptureRefusalReader
	ChildResultLabels          seam.ChildResultLabelReader
	Lanes                      *Lanes
	// StateSources own pushed topics (state_push.go); Publish hands each the router's sink.
	StateSources []StateSource
	// StateFanout, when supplied, is already bound once by the host composition.
	StateFanout *StateFanout
	// StateObserver also receives every topic the sources report, for the
	// host's own services (internal/statewatch). Nil is valid.
	StateObserver seam.StateChangeSink
	Log           *slog.Logger
	// StageRect consumes gormlin.stage.rect.v1 (route_stagerect.go).
	StageRect StageRectHandler
	// WindowControl consumes gormlin.window.control.v1
	// (route_windowcontrol.go). Nil is a valid, unwired state.
	WindowControl WindowControlHandler
	ShellZoom     ShellZoomHandler
	// BrowserControl consumes gormlin.browser.control.v1. Nil is a valid,
	// unwired state and produces a typed route-unavailable reply.
	BrowserControl        BrowserControlHandler
	ClipboardResult       ClipboardResultHandler
	Teams                 seam.TeamsAuthority
	Heartbeats            seam.HeartbeatControl
	Review                seam.ReviewControl
	RunArtifacts          seam.RunArtifactsControl
	FileOpen              seam.FileOpener      // gormlin.file.open.v1 (route_file_open.go)
	Artifacts             seam.ArtifactService // gormlin.artifacts.*.v1 (route_artifacts.go); nil is a valid, unwired state
	Alerts                seam.AlertsAuthority
	Palace                seam.PalaceStore
	PalaceDatabaseCreator seam.PalaceDatabaseCreator
	PalaceMemory          seam.PalaceMemoryService
	PalaceSemantic        seam.PalaceSemanticService
	// PalaceRecall consumes gormlin.palace.recall.query.v1
	// (route_palace_recall.go). Nil is a valid, unwired state and produces a
	// typed route-unavailable reply rather than an empty recall page.
	PalaceRecall        seam.PalaceRecallService
	PalaceCitations     seam.PalaceCitationsService
	PalaceBootstrap     seam.PalaceBootstrapService
	PalaceSimilarity    seam.PalaceSimilarityService
	PalaceIndex         seam.PalaceIndexService
	PalaceGraph         seam.PalaceGraphService
	PalaceGraphMutation seam.PalaceGraphMutationService
	// GoalAuthority owns durable goal state shared with the primary-agent tools.
	GoalAuthority seam.GoalAuthority
	// GoalEfficiency is the optional human operator authority for explicit,
	// versioned goal comparisons. It does not create or allocate usage evidence.
	GoalEfficiency seam.GoalEfficiencyAuthority
	// RoutePools is Admin's list/save/delete of named route pools.
	RoutePools RoutePoolAdmin
	// SecureBrowsing is Admin's SSO settings, sign-in and sign-out (sso.Authority).
	SecureBrowsing SecureBrowsingAdmin
	// DiscordAdmin reads and applies the operator-bound Discord integration.
	// Its endpoint is always the host-stamped endpoint below.
	DiscordAdmin seam.DiscordAdminAuthority
	// DiscordDelivery exposes durable sink receipts and explicit rerouting.
	DiscordDelivery     seam.DiscordDeliveryOperator
	OnboardingLocal     seam.OnboardingLocalModels
	OnboardingWorkspace seam.WorkspaceChooser
	OnboardingAPIKey    seam.OnboardingAPIKey
	// CredentialDiscovery and SourceModels consume the additive machine-fact
	// seams (route_credential_discovery.go). Nil is a valid, unwired state and
	// produces a typed route-unavailable reply.
	CredentialDiscovery seam.CredentialDiscovery
	SourceModels        seam.SourceModels
	// PalaceEmbedders lists embedder choices for Admin; nil refuses route-unavailable.
	PalaceEmbedders seam.PalaceEmbedderLister
	// The two Claude Code setup callbacks: installation retains explicit consent,
	// while sign-in is a direct operator launch. Nil is a valid, unwired state that
	// refuses capability-not-wired rather than reporting an action that never ran.
	ClaudeCodeInstall ClaudeCodeInstallHandler
	ClaudeCodeSignIn  ClaudeCodeSignInHandler
	// NativeFilePick consumes gormlin.native.file-pick.v1
	// (route_native_filepick.go): the host opens the running OS's own GUI file
	// chooser so no surface asks anyone to type a path. Nil is a valid, unwired
	// state and produces a capability-not-wired refusal.
	NativeFilePick NativeFilePickHandler
	// ShellFocusObservation is a read-only native focus snapshot requested by
	// the fixed, trusted shell UI diagnostic event. Nil disables the observer.
	ShellFocusObservation ShellFocusObservationHandler
	// ShellFocusDebugEnabled avoids native readback when shell debug is not selected.
	ShellFocusDebugEnabled func() bool
	// ShellPointerDown takes the keyboard from a page when the operator presses
	// a pointer button in the application's controls (ui_event_pointer.go).
	// Nil before the browser is composed: the report is acknowledged and dropped.
	ShellPointerDown ShellPointerDownHandler
	// BrowserExtensions consumes gormlin.browser.extensions.v1
	// (route_browser_extensions.go) and is subscribed once at Attach so every
	// change Chrome reports reaches the page. Nil refuses capability-not-wired.
	BrowserExtensions seam.BrowserExtensionAuthority
	// BrowserExtensionFolderPick opens the native folder chooser for the
	// extensions panel's pick_folder action.
	BrowserExtensionFolderPick BrowserExtensionFolderPickHandler
	// ChatFirstPaint is called once for each chat.first_paint UI event: the page
	// reports that the open conversation's newest messages are on screen. The
	// browser's startup gate waits on it (cmd/gormlin). Nil is valid: the event
	// is logged and acknowledged only. It runs on the request goroutine, so it
	// must return at once.
	ChatFirstPaint    ChatFirstPaintHandler
	ImageNotPresented ImageNotPresentedHandler
	// SurfaceKind is stamped by host composition; page fields cannot select it.
	SurfaceKind string
	// ChatOnly serves saved history while the live model owners are starting.
	ChatOnly bool
}

// ChatFirstPaintHandler receives the conversation id and the scalar fields the
// page attached to chat.first_paint (strings, numbers, bools; credential-named
// fields are already dropped).
type ChatFirstPaintHandler func(conversationID seam.OpaqueID, fields map[string]any)

// ImageNotPresentedHandler queues a host-authored observation for the conversation.
type ImageNotPresentedHandler func(context.Context, seam.AttachmentCoordinate, string, string, string) (string, error)
