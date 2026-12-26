package dagcontrol

import (
	"context"
	"log/slog"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jeffpierce/gormlin/internal/config"
	"github.com/jeffpierce/gormlin/internal/conversation"
	"github.com/jeffpierce/gormlin/internal/dag"
	"github.com/jeffpierce/gormlin/internal/homes"
	"github.com/jeffpierce/gormlin/internal/providerconfig"
	"github.com/jeffpierce/gormlin/internal/seam"
)

type observedCancel struct {
	mu        sync.Mutex
	outcome   seam.CancelOutcome
	calls     int
	operation seam.OpaqueID
}

func (m *observedCancel) Cancel(_ context.Context, operation seam.OpaqueID) (seam.CancelOutcome, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.calls++
	m.operation = operation
	return m.outcome, nil
}

type cancelRouteFixture struct {
	service       *Service
	conversations *conversation.Store
	endpoint      seam.SurfaceEndpoint
	runID         seam.OpaqueID
	taskID        seam.OpaqueID
	attemptID     seam.OpaqueID
	workOrigin    seam.OpaqueID
	logs          *eventLog
	messages      *observedCancel
	realStops     int
	root          string
}

func newCancelRouteFixture(t *testing.T) *cancelRouteFixture {
	t.Helper()
	ctx, root := context.Background(), t.TempDir()
	h, err := homes.Open(root, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = h.Close() })
	logs := &eventLog{}
	logger := slog.New(slog.NewTextHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	desc, ok := providerconfig.DefaultRegistry().Lookup(providerconfig.RouteTypeAnthropicAPIMessages)
	if !ok {
		t.Fatal("Anthropic route descriptor unavailable")
	}
	seed := config.Defaults().WithDataRoot(root)
	seed.Providers = &config.ProviderState{RouteGenerations: map[string]int{"route": 4}, Desired: providerconfig.Desired{
		SchemaVersion: providerconfig.SchemaVersion,
		Vendors:       []providerconfig.Vendor{{ID: desc.VendorID, Label: "fixture", Enabled: true}},
		Accounts:      []providerconfig.Account{{ID: "account", VendorID: desc.VendorID, Label: "fixture", Enabled: true}},
		BillingLanes:  []providerconfig.BillingLane{{ID: "payer", IntendedClass: desc.IntendedBillingClass}},
		Credentials:   []providerconfig.CredentialReference{{ID: "credential", AccountID: "account", SourceID: "source", Enabled: true, Uses: []providerconfig.CredentialUse{{RouteID: "route", Modes: []seam.ExecutionMode{seam.ExecutionModeOrdinary}, ExpectedCredentialClass: desc.CredentialClass}}}},
		Routes:        []providerconfig.Route{{ID: "route", AccountID: "account", TypeID: desc.ID, CredentialID: "credential", BillingLaneID: "payer", Modes: []seam.ExecutionMode{seam.ExecutionModeOrdinary}, Enabled: true}},
	}}
	authority, err := config.OpenAuthorityWithOptions(ctx, h, seed, config.InitialSeedOptions{}, logger)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(authority.Close)
	conversations := conversation.NewStore(h, logger)
	if err = conversations.EnableTranscriptFiles(filepath.Join(root, "transcripts")); err != nil {
		t.Fatal(err)
	}
	endpoint, err := conversations.OpenEndpoint(ctx, seam.NewOpaqueID())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conversations.CloseEndpoint(ctx, endpoint) })
	conversations.SetCurrentEndpoint(endpoint)
	conversations.SetStandingAgentAuthority(authority)
	created, err := conversations.NewConversation(ctx, seam.NewConversationCommand{CatalogActionOwner: seam.CatalogActionOwner{CommandID: seam.NewOpaqueID(), Endpoint: endpoint}})
	if err != nil {
		t.Fatal(err)
	}
	route := &seam.RouteModelCoordinate{RouteModelIntent: seam.RouteModelIntent{AccountID: "account", RouteInstanceID: "route", RouteTypeID: seam.OpaqueID(desc.ID), RouteGeneration: 4,
		CredentialReference: "credential", CredentialGeneration: 7, ConfigurationRevision: authority.Current().Revision, BillingLaneID: "payer", VendorModelID: "fixture-model", ExecutionMode: seam.ExecutionModeOrdinary}, ObservationAt: time.Now().UTC()}
	store, err := dag.NewStore(dag.StoreConfig{Homes: h, Conversations: conversations, Configuration: authority, Logger: logger})
	if err != nil {
		t.Fatal(err)
	}
	createdRun, err := store.CreateDAG(ctx, seam.DAGCreateCommand{AttachmentCoordinate: seam.AttachmentCoordinate{Endpoint: endpoint,
		AttachmentID: created.Attachment.AttachmentID, AttachmentRevision: created.Attachment.Revision, ConversationID: created.Conversation.ConversationID},
		CommandID: seam.NewOpaqueID(), ExpectedHeadID: created.Conversation.HeadID, ExpectedGeneration: created.Conversation.Generation,
		ExpectedConfigRevision: authority.Current().Revision, ParentRouteModel: route,
		Definition: seam.DAGDefinition{Title: "stop delivery fixture", Tasks: []seam.DAGTaskSpec{{Key: "task", Title: "Task", StandingAgentID: seam.StandingAgentID, Instructions: "fixture", RouteModel: route}}}})
	if err != nil {
		t.Fatal(err)
	}
	if count, err := store.Advance(ctx, createdRun.RunID, 1); err != nil || count != 1 {
		t.Fatalf("admit route fixture task: count=%d err=%v", count, err)
	}
	snapshot, err := store.QueryDAG(ctx, seam.DAGQuery{RunID: createdRun.RunID})
	if err != nil || snapshot.Run == nil || len(snapshot.Run.Tasks) != 1 || len(snapshot.Run.Tasks[0].Attempts) != 1 {
		t.Fatalf("read active route fixture: %+v %v", snapshot.Run, err)
	}
	task, attempt := snapshot.Run.Tasks[0], snapshot.Run.Tasks[0].Attempts[0]
	messages := &observedCancel{outcome: seam.CancelledBeforeStart}
	service, err := New(ctx, Config{Store: store, Conversations: conversations, Messages: messages, Logger: logger, MessageRegistryReady: func() bool { return true }})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(service.Close)
	f := &cancelRouteFixture{service: service, conversations: conversations, endpoint: endpoint, runID: createdRun.RunID,
		taskID: task.TaskID, attemptID: attempt.AttemptID, workOrigin: attempt.WorkOriginID, logs: logs, messages: messages, root: root}
	service.flight.stopChildWork = func(ctx context.Context, producer *conversation.WorkProducer, command seam.ChildStopCommand) (seam.WorkerRosterStopReply, error) {
		_, err := conversations.StopChildWork(ctx, producer, command)
		if err == nil {
			f.realStops++
		}
		return seam.WorkerRosterStopReply{}, err
	}
	return f
}

func (f *cancelRouteFixture) control(t *testing.T, reply seam.WorkerRosterStopReply, outcome seam.CancelOutcome) {
	t.Helper()
	f.messages.mu.Lock()
	f.messages.outcome = outcome
	f.messages.mu.Unlock()
	f.service.flight.stopChildWork = func(ctx context.Context, producer *conversation.WorkProducer, command seam.ChildStopCommand) (seam.WorkerRosterStopReply, error) {
		_, err := f.conversations.StopChildWork(ctx, producer, command)
		if err == nil {
			f.realStops++
		}
		return reply, err
	}
	result, err := f.service.ControlDAG(context.Background(), seam.DAGTaskCommand{Endpoint: f.endpoint, CommandID: seam.NewOpaqueID(),
		Action: seam.DAGActionCancel, RunID: f.runID, TaskID: f.taskID})
	if err != nil || result.Disposition != "cancel_requested" {
		t.Fatalf("real cancel route result=%+v err=%v", result, err)
	}
	if f.realStops != 1 {
		t.Fatalf("route did not reach the conversation stop authority: calls=%d", f.realStops)
	}
}

// savedResponse is the response a Stop got: kept for the sweep, then in the run file.
func (f *cancelRouteFixture) savedResponse(t *testing.T) string {
	t.Helper()
	kept := f.service.flight.response(f.attemptID) // first: the sweep records it before it drops it
	if kept != "" {
		return kept
	}
	snapshot, err := f.service.QueryDAG(context.Background(), seam.DAGQuery{RunID: f.runID})
	if err != nil || snapshot.Run == nil {
		t.Fatalf("read run: %v", err)
	}
	return snapshot.Run.Tasks[0].Attempts[0].CancelResponse
}

func (f *cancelRouteFixture) assertDelivered(t *testing.T, response string, cancelCalls int, operation seam.OpaqueID, cause string) {
	t.Helper()
	f.messages.mu.Lock()
	calls, gotOperation := f.messages.calls, f.messages.operation
	f.messages.mu.Unlock()
	if calls != cancelCalls || (operation != "" && gotOperation != operation) {
		t.Fatalf("message cancel calls=%d operation=%q, want calls=%d operation=%q", calls, gotOperation, cancelCalls, operation)
	}
	if got := f.savedResponse(t); got != response {
		t.Fatalf("saved delivery response=%q, want %q", got, response)
	}
	f.logs.mu.Lock()
	log := f.logs.buf.String()
	f.logs.mu.Unlock()
	if !strings.Contains(log, `msg="DAG stop delivered to attempt"`) || strings.Contains(log, `msg="DAG stop not delivered to attempt"`) {
		t.Fatalf("delivery receipt missing or refusal still logged:\n%s", log)
	}
	if cause != "" && !strings.Contains(log, "cause="+cause) {
		t.Fatalf("delivery log omitted cause %q:\n%s", cause, log)
	}
}
