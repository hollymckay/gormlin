package dagcontrol_test

import (
	"cmp"
	"context"
	"encoding/json"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jeffpierce/gormlin/internal/config"
	"github.com/jeffpierce/gormlin/internal/conversation"
	"github.com/jeffpierce/gormlin/internal/dag"
	"github.com/jeffpierce/gormlin/internal/dagcontrol"
	"github.com/jeffpierce/gormlin/internal/homes"
	"github.com/jeffpierce/gormlin/internal/jobcontrol"
	"github.com/jeffpierce/gormlin/internal/message"
	"github.com/jeffpierce/gormlin/internal/providerconfig"
	"github.com/jeffpierce/gormlin/internal/providerruntime"
	"github.com/jeffpierce/gormlin/internal/seam"
	"github.com/jeffpierce/gormlin/internal/tools"
	toolsdag "github.com/jeffpierce/gormlin/internal/tools/dag"
	"github.com/jeffpierce/gormlin/internal/tools/daghold"
	"github.com/jeffpierce/gormlin/internal/tools/taskcomplete"
	"github.com/jeffpierce/gormlin/internal/usage"
	"github.com/jeffpierce/gormlin/internal/workexecution"
)

// turnRig runs Jobs workers through the real conversation store, DAG store,
// message authority, tool registry, work executor and DAG service. Only the
// provider is scripted.
type turnRig struct {
	t             testing.TB
	ctx           context.Context
	root          string
	mode          seam.ExecutionMode
	tier          seam.PermissionTier
	homes         *homes.Homes
	conversations *conversation.Store
	configuration *config.Authority
	store         *dag.Store
	service       *dagcontrol.Service
	messages      *message.Authority
	executor      *workexecution.Executor
	endpoint      seam.SurfaceEndpoint
	parent        seam.AttachmentCoordinate
	head          seam.ConversationCoordinate
	route         *seam.RouteModelCoordinate
	provider      *scriptedProvider
	log           *slog.Logger
	logs          *rigLog
	usage         *heldUsage
	turns         seam.TaskTurnOwner                          // what the executor asks; the DAG store unless a test wraps it
	judge         func(seam.TaskTurnOwner) seam.TaskTurnOwner // wraps the DAG store as the judge of ended turns, when a test does
	tools         []func(*tools.Registry)
	ready         chan struct{}         // holds the executor's first pass, as the host does until it is published
	parked        string                // a tool call that reads as a worker waiting for an answer
	early         func(*turnRig)        // runs before the work executor starts and settles what a restart left
	commands      *jobcontrol.Authority // runs real commands, when a test registers exec
	workspace     *rigWorkspace         // the runs' git repository, when a test gives one
	folder        string                // the general workspace folder; the data root unless a test names another

	sweep func(context.Context, seam.OpaqueID) error // stops the commands a stopped worker left running
	goals seam.GoalExecutionSnapshotAuthority        // holds a child conversation's automatic work, when a test gives one
}

type rigOption func(*turnRig)

func openTurnRig(t testing.TB, root string, script map[string][]reply, options ...rigOption) *turnRig {
	t.Helper()
	r := &turnRig{t: t, ctx: context.Background(), root: root, mode: seam.ExecutionModeOrdinary, tier: seam.PermissionTierPlan, logs: &rigLog{},
		provider: &scriptedProvider{script: script, keys: map[seam.OpaqueID]string{}, last: map[seam.OpaqueID]seam.OpaqueID{}}}
	for _, option := range options {
		option(r)
	}
	r.provider.native = r.mode == seam.ExecutionModeNativeAgent
	r.log = slog.New(slog.NewTextHandler(r.logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	fatal := func(err error) {
		if err != nil {
			t.Helper()
			t.Fatal(err)
		}
	}
	var err error
	r.homes, err = homes.Open(root, r.log)
	fatal(err)
	t.Cleanup(func() {
		_ = r.homes.Jobs.FlushActiveSet(10 * time.Second)
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = r.homes.CloseWithin(ctx)
	})
	routeType := providerconfig.RouteTypeAnthropicAPIMessages
	if r.provider.native {
		routeType = providerconfig.RouteTypeOpenAISubscriptionAppServer
	}
	desc, ok := providerconfig.DefaultRegistry().Lookup(routeType)
	if !ok {
		t.Fatal("route descriptor unavailable")
	}
	seed := config.Defaults().WithDataRoot(root)
	seed.Providers = &config.ProviderState{RouteGenerations: map[string]int{"route": 4}, Desired: providerconfig.Desired{
		SchemaVersion: providerconfig.SchemaVersion,
		Vendors:       []providerconfig.Vendor{{ID: desc.VendorID, Label: "fixture", Enabled: true}},
		Accounts:      []providerconfig.Account{{ID: "account", VendorID: desc.VendorID, Label: "fixture", Enabled: true}},
		BillingLanes:  []providerconfig.BillingLane{{ID: "payer", IntendedClass: desc.IntendedBillingClass}},
		Credentials:   []providerconfig.CredentialReference{{ID: "credential", AccountID: "account", SourceID: "source", Enabled: true, Uses: []providerconfig.CredentialUse{{RouteID: "route", Modes: []seam.ExecutionMode{r.mode}, ExpectedCredentialClass: desc.CredentialClass}}}},
		Routes:        []providerconfig.Route{{ID: "route", AccountID: "account", TypeID: desc.ID, CredentialID: "credential", BillingLaneID: "payer", Modes: []seam.ExecutionMode{r.mode}, Enabled: true}},
	}}
	r.configuration, err = config.OpenAuthorityWithOptions(r.ctx, r.homes, seed, config.InitialSeedOptions{}, r.log)
	fatal(err)
	t.Cleanup(r.configuration.Close)
	revision := r.configuration.Current().Revision
	r.route = &seam.RouteModelCoordinate{RouteModelIntent: seam.RouteModelIntent{AccountID: "account", RouteInstanceID: "route", RouteTypeID: seam.OpaqueID(desc.ID), RouteGeneration: 4,
		CredentialReference: "credential", CredentialGeneration: 7, ConfigurationRevision: revision, BillingLaneID: "payer", VendorModelID: "fixture-model", ExecutionMode: r.mode}, ObservationAt: time.Now().UTC()}
	r.conversations = conversation.NewStore(r.homes, r.log)
	r.usage = &heldUsage{Store: usage.NewStore(r.homes, r.log), waiting: map[seam.OpaqueID]seam.OpaqueID{}}
	r.conversations.SetUsageAttemptSource(r.usage.Store)
	fatal(r.conversations.EnableTranscriptFiles(filepath.Join(root, "transcripts")))
	// One principal for every rig: it is read once per process, and a restart keeps it.
	fatal(r.homes.Settings.Write("principal", map[string]string{"id": "2f0c5f3a9d6e4b7c8a1b0d9e7f6a5c4b"}))
	r.endpoint, err = r.conversations.OpenEndpoint(r.ctx, seam.NewOpaqueID())
	fatal(err)
	r.conversations.SetCurrentEndpoint(r.endpoint)
	r.conversations.SetStandingAgentAuthority(r.configuration)
	r.store, err = dag.NewStore(dag.StoreConfig{Homes: r.homes, Conversations: r.conversations, Configuration: r.configuration, Logger: r.log, ResolveWorkspace: r.workspace.resolver(r),
		WorkerWaiting: func(op seam.OpaqueID, call string) bool {
			return call == r.parked || r.messages != nil && r.messages.IsOperatorWaiting(op, call)
		}})
	fatal(err)
	if r.judge == nil {
		r.judge = func(owner seam.TaskTurnOwner) seam.TaskTurnOwner { return owner }
	}
	r.conversations.SetTaskTurnOwner(r.judge(r.store))
	r.conversations.SetDAGNoticeOwner(r.store.ParentNoticeLost, r.store.ParentNoticeOver)
	r.conversations.SetDAGWorkerTargetQualifier(r.store.QualifyWorkerTarget)
	switch held := r.turns.(type) {
	case nil:
		r.turns = r.store
	case *heldTurns:
		held.inner = r.store
	}
	r.startMessages(revision, desc)
	r.service, err = dagcontrol.New(r.ctx, dagcontrol.Config{Store: r.store, Conversations: r.conversations, Messages: r.messages, Logger: r.log,
		CancelCommands: r.sweep, MessageRegistryReady: func() bool { return true }, RunChanges: r.homes.Jobs.ObserveChanges})
	fatal(err)
	t.Cleanup(r.service.Close)
	if r.early != nil {
		r.early(r)
	}
	r.executor, err = workexecution.New(r.ctx, workexecution.Config{Store: r.conversations, Messages: r.messages, Endpoint: r.endpoint, ReadConfig: r.configuration.Read, Logger: r.log, TaskTurns: r.turns, Ready: r.ready,
		OpenProducer: func(ctx, lifetime context.Context, wanted seam.WorkProducerIdentity) (*conversation.WorkProducer, error) {
			producer, _, err := r.store.OpenWorkProducer(ctx, lifetime, wanted.ResourceID)
			return producer, err
		}})
	fatal(err)
	t.Cleanup(r.executor.Close)
	return r
}

func (r *turnRig) startMessages(revision uint64, desc providerconfig.RouteTypeDescriptor) {
	t := r.t
	runtime := providerruntime.New(providerruntime.Options{})
	t.Cleanup(runtime.Close)
	var credential seam.CredentialHandle = rigCredential{}
	if r.provider.native {
		credential = nativeRigCredential{}
	}
	key := providerruntime.ResourceKey{RouteInstanceID: "route", Generation: 4}
	candidate, err := runtime.PrepareRoutes(revision, nil, []providerruntime.RouteResource{{Key: key, AccountID: "account", RouteType: seam.OpaqueID(desc.ID), CredentialReference: "credential", CredentialGeneration: 7,
		Credential: credential, AdapterForModel: func(seam.BindingCoordinate) (seam.ProviderAdapter, error) {
			if r.provider.native {
				return nativeProvider{r.provider}, nil
			}
			return r.provider, nil
		}}},
		[]providerruntime.ResourceOwner{{Key: key, Close: func(context.Context) error { return nil }}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = runtime.Activate(r.ctx, 0, candidate, func(context.Context, providerruntime.ActivationProposal) (providerruntime.CommitState, error) {
		return providerruntime.Committed, nil
	}); err != nil {
		t.Fatal(err)
	}
	registry := tools.NewRegistry()
	registry.Register(tools.ToolDefinition{Name: "web_search", Description: "test tool", InputSchema: json.RawMessage(`{"type":"object"}`)}, func(context.Context, tools.ToolCall) (string, error) {
		return "probed", nil
	})
	registry.RegisterJobsWorkerTool(taskcomplete.Definition(), taskcomplete.Handler(r.store))
	registry.MustMountFamily(tools.DAGFamily, tools.Member{Def: toolsdag.Definition(), Handler: toolsdag.Handler(toolsdag.Config{Lifetime: r.ctx, Store: r.conversations, Control: r.store, Endpoint: r.endpoint, ReadConfig: r.configuration.Read, Reports: r.store, QualifyRouteModel: r.qualifyRoute})})
	registry.MustMountFamily(tools.DAGFamily, tools.Member{Implicit: "task_hold", Wait: []string{"task_hold"}, Def: daghold.Definition(), Handler: daghold.Handler(rigHolds{r})})
	r.workspace.mount(r, registry)
	for _, add := range r.tools {
		add(registry)
	}
	var foreground seam.ForegroundCommandJobs
	if r.commands != nil {
		foreground = r.commands
	}
	r.messages = message.New(message.Config{ForegroundJobs: foreground, GoalExecutions: r.goals, Runtime: runtime, Store: r.conversations, Journal: r.conversations, LiveControls: r.conversations, UsageStore: r.usage, Classifier: rigClassifier{}, Tools: registry, Logger: r.log, ReadConversationWorkspace: r.conversations,
		ConfigRevision: seam.ConfigRevisionInt(int64(revision)),
		ReadAdmissionConfig: func(context.Context) (seam.ConfigRevision, seam.GeneralSettings, error) {
			return seam.ConfigRevisionInt(int64(revision)), seam.GeneralSettings{DefaultPermissionTier: r.tier, WorkspaceRoot: cmp.Or(r.folder, r.root)}, nil
		},
		ReadRouteModelChoice: r.qualifyRoute})
	t.Cleanup(r.messages.Close)
}

// submit starts a run. Each task's brief names its key, which is how the
// scripted provider knows whose turn it answers.
func (r *turnRig) submit(tasks ...seam.DAGTaskSpec) seam.OpaqueID {
	r.t.Helper()
	created, err := r.conversations.NewConversation(r.ctx, seam.NewConversationCommand{CatalogActionOwner: seam.CatalogActionOwner{CommandID: seam.NewOpaqueID(), Endpoint: r.endpoint}})
	if err != nil {
		r.t.Fatal(err)
	}
	r.parent = seam.AttachmentCoordinate{Endpoint: r.endpoint, AttachmentID: created.Attachment.AttachmentID, AttachmentRevision: created.Attachment.Revision, ConversationID: created.Conversation.ConversationID}
	for i := range tasks {
		tasks[i].Title, tasks[i].StandingAgentID, tasks[i].RouteModel = "Task "+tasks[i].Key, cmp.Or(tasks[i].StandingAgentID, seam.StandingAgentID), r.route
		tasks[i].Instructions = "BRIEF " + tasks[i].Key + ". Do the work."
	}
	run, err := r.store.CreateDAG(r.ctx, seam.DAGCreateCommand{AttachmentCoordinate: r.parent, CommandID: seam.NewOpaqueID(), ExpectedHeadID: created.Conversation.HeadID,
		ExpectedGeneration: created.Conversation.Generation, ExpectedConfigRevision: r.configuration.Current().Revision, ParentRouteModel: r.route,
		Definition: seam.DAGDefinition{Title: "turn fixture", Tasks: tasks}})
	if err != nil {
		r.t.Fatal(err)
	}
	return run.RunID
}

func (r *turnRig) run(id seam.OpaqueID) seam.DAGRunSnapshot {
	r.t.Helper()
	snapshot, err := r.store.QueryDAG(r.ctx, seam.DAGQuery{RunID: id})
	if err != nil || snapshot.Run == nil {
		r.t.Fatalf("read run: %v", err)
	}
	return *snapshot.Run
}

func (r *turnRig) task(id seam.OpaqueID, key string) seam.DAGTaskSnapshot {
	r.t.Helper()
	for _, t := range r.run(id).Tasks {
		if t.Spec.Key == key {
			return t
		}
	}
	r.t.Fatalf("no task %s", key)
	return seam.DAGTaskSnapshot{}
}

// until waits for a condition on real state; it fails with the log's tail.
func (r *turnRig) until(what string, done func() bool) {
	r.t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for !done() {
		if time.Now().After(deadline) {
			log := r.logs.String()
			if path := os.Getenv("GORMLIN_TASK_TURN_LOG"); path != "" {
				_ = os.WriteFile(path, []byte(log), 0o600)
			}
			var notable []string
			for _, line := range strings.Split(log, "\n") {
				if strings.Contains(line, "level=WARN") || strings.Contains(line, "level=ERROR") {
					notable = append(notable, line)
				}
			}
			r.t.Fatalf("%s did not happen\n%s", what, strings.Join(notable[max(0, len(notable)-10):], "\n"))
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// wakes are the child results waiting for or delivered to the run's parent.
func (r *turnRig) wakes() []string {
	var out []string
	for _, line := range strings.Split(r.logs.String(), "\n") {
		if strings.Contains(line, "msg=conversation.child.result_published") {
			out = append(out, line)
		}
	}
	return out
}

// parentText is everything the parent conversation was sent.
func (r *turnRig) parentText() string {
	var out strings.Builder
	for _, turn := range r.provider.seen("") {
		if turn.conversation == r.parent.ConversationID {
			out.WriteString(turn.input)
		}
	}
	return out.String()
}

func TestMain(m *testing.M) {
	if root := os.Getenv(restartRoot); root != "" {
		stopDuringTask(root)
	}
	os.Exit(m.Run())
}
