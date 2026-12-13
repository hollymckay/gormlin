package conversation

import (
	"bytes"
	"context"
	"log/slog"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/jeffpierce/gormlin/internal/config"
	"github.com/jeffpierce/gormlin/internal/homes"
	"github.com/jeffpierce/gormlin/internal/providerconfig"
	"github.com/jeffpierce/gormlin/internal/seam"
)

type jobSourceUsageFixture struct{ view seam.UsageAttemptView }

func (f jobSourceUsageFixture) AttemptsByID(_ context.Context, ids []seam.OpaqueID) ([]seam.UsageAttemptView, error) {
	if len(ids) == 1 && ids[0] == f.view.Attribution.AttemptID {
		return []seam.UsageAttemptView{f.view}, nil
	}
	return nil, nil
}
func (f jobSourceUsageFixture) AttemptsByOperation(_ context.Context, _ seam.OpaqueID) ([]seam.UsageAttemptView, error) {
	return nil, nil
}

func TestJobSourceQualificationWithoutOldConfiguration(t *testing.T) {
	ctx := context.Background()
	const revision = 987654321
	if _, err := config.ReadActiveRevision(ctx, revision); err == nil {
		t.Fatal("fixture requires the accepted revision to be unavailable")
	}
	selectedBinding := seam.BindingCoordinate{ModelBindingID: "binding", AccountID: "account", RouteInstanceID: "route", RouteTypeID: "type",
		RouteGeneration: 1, VendorModelID: "model", ExecutionMode: seam.ExecutionModeOrdinary}
	metadata := seam.UsageBindingMetadata{VendorID: "vendor", BillingLaneID: "payer"}
	acceptedMetadata := metadata
	acceptedMetadata.BillingLaneID = "accepted-payer"
	accepted := seam.Accepted{Envelope: seam.Envelope{SchemaVersion: seam.SchemaAccepted, OperationID: "job-source-revision-op", ConfigRevision: seam.ConfigRevisionInt(revision)},
		CommandID: "command", ReceiptID: "receipt", MessageID: "message", ConversationID: "conversation", StandingAgentID: "agent",
		ConversationHeadID: "head", ExpectedConversationGeneration: 2, State: seam.AcceptanceAccepted,
		SelectedBinding:  selectedBinding,
		ProviderSnapshot: &seam.AcceptedProviderSnapshot{Metadata: acceptedMetadata, CredentialReferenceID: "accepted-credential", CredentialGeneration: 2}}
	origin := seam.AcceptedOrigin{Kind: "local-gui", AttachmentCoordinate: seam.AttachmentCoordinate{ConversationID: "conversation", Endpoint: seam.SurfaceEndpoint{EndpointID: "endpoint", PrincipalID: "principal"}}}
	if err := admitDispatchIntent(dispatchIntent{OperationID: string(accepted.OperationID), Accepted: accepted, Origin: origin}); err != nil {
		t.Fatal(err)
	}
	RecordToolStarted(accepted.OperationID, "tool")
	usageSource.mu.Lock()
	previous := usageSource.source
	usageSource.source = jobSourceUsageFixture{seam.UsageAttemptView{Attribution: seam.UsageAttribution{AttemptID: "attempt", OperationID: accepted.OperationID,
		SelectedBinding: selectedBinding, Metadata: metadata, CredentialReferenceID: "credential", CredentialGeneration: 3}}}
	usageSource.mu.Unlock()
	t.Cleanup(func() {
		usageSource.mu.Lock()
		usageSource.source = previous
		usageSource.mu.Unlock()
		ForgetOperation(accepted.OperationID)
		journal.mu.Lock()
		delete(journal.intents, string(accepted.OperationID))
		journal.mu.Unlock()
	})
	producer := seam.JobProducer{PrincipalID: "principal", OperationID: accepted.OperationID, UsageAttemptID: "attempt", ToolCallID: "tool",
		ConversationID: "conversation", StandingAgentID: "agent", ConfigRevision: accepted.ConfigRevision, Origin: &origin}
	var logs bytes.Buffer
	store := &Store{log: slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug}))}
	qualified, parent, err := store.QualifyJobProducer(ctx, producer)
	if err != nil || !reflect.DeepEqual(qualified, producer) || parent.RouteModel != nil ||
		parent.Binding.CredentialReferenceID != "credential" || parent.Binding.BillingLaneID != "payer" ||
		parent.UsageAttemptID != "attempt" || parent.ConfigRevision.String() != "987654321" {
		t.Fatalf("usage-derived legacy authority changed or refused: producer=%+v parent=%+v err=%v", qualified, parent, err)
	}
}

func TestLegacyJobSourceDoesNotInventSourceFromLaterConfiguration(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	log := slog.New(slog.DiscardHandler)
	h, err := homes.Open(root, log)
	if err != nil {
		t.Fatal(err)
	}
	descriptor, ok := providerconfig.DefaultRegistry().Lookup("RT-OPENAI-API-HTTP")
	if !ok {
		t.Fatal("Anthropic route descriptor missing")
	}
	desired := providerconfig.Desired{SchemaVersion: providerconfig.SchemaVersion,
		Vendors:      []providerconfig.Vendor{{ID: descriptor.VendorID, Enabled: true}},
		Accounts:     []providerconfig.Account{{ID: "account", VendorID: descriptor.VendorID, Label: "Account", Enabled: true}},
		BillingLanes: []providerconfig.BillingLane{{ID: "payer", IntendedClass: descriptor.IntendedBillingClass}},
		Credentials: []providerconfig.CredentialReference{{ID: "credential", AccountID: "account", SourceID: "LATER-SOURCE", Enabled: true,
			Uses: []providerconfig.CredentialUse{{RouteID: "route", Modes: []seam.ExecutionMode{seam.ExecutionModeOrdinary}, ExpectedCredentialClass: descriptor.CredentialClass}}}},
		Routes: []providerconfig.Route{{ID: "route", AccountID: "account", TypeID: descriptor.ID, CredentialID: "credential", BillingLaneID: "payer",
			Modes: []seam.ExecutionMode{seam.ExecutionModeOrdinary}, Enabled: true, Settings: []byte(`{"schema_version":1,"base_url":"https://api.example.test/v1"}`)}},
		Bindings: []providerconfig.Binding{{ID: "binding", RouteID: "route", VendorModelID: "gpt-5.1", Mode: seam.ExecutionModeOrdinary, BillingLaneID: "payer", Enabled: true}}}
	state, err := config.BuildProviderState(desired, map[string]int{"route": 1}, providerconfig.DefaultRegistry())
	if err != nil {
		t.Fatal(err)
	}
	seed := config.Defaults().WithDataRoot(filepath.Clean(root))
	seed.Providers = &state
	seed.ProviderOrigin = config.LegacyAdoptedProviderOrigin
	authority, err := config.OpenAuthorityWithOptions(ctx, h, seed, config.InitialSeedOptions{}, log)
	if err != nil {
		t.Fatalf("open authority: %v", err)
	}
	defer authority.Close()
	if _, err := authority.ApplyDebugModules([]string{"bridge"}); err != nil {
		t.Fatalf("advance live config: %v", err)
	}

	choice := seam.BindingCoordinate{ModelBindingID: "binding", AccountID: "account", RouteInstanceID: "route", RouteTypeID: seam.OpaqueID(descriptor.ID),
		RouteGeneration: 1, VendorModelID: "gpt-5.1", ExecutionMode: seam.ExecutionModeOrdinary}
	metadata := seam.UsageBindingMetadata{VendorID: descriptor.VendorID, BillingLaneID: "payer"}
	accepted := seam.Accepted{Envelope: seam.Envelope{SchemaVersion: seam.SchemaAccepted, OperationID: "job-source-later-source-op", ConfigRevision: seam.ConfigRevisionInt(1)},
		CommandID: "command", ReceiptID: "receipt", MessageID: "message", ConversationID: "conversation", StandingAgentID: "agent", ConversationHeadID: "head",
		ExpectedConversationGeneration: 2, State: seam.AcceptanceAccepted, SelectedBinding: choice,
		ProviderSnapshot: &seam.AcceptedProviderSnapshot{Metadata: metadata, CredentialReferenceID: "credential", CredentialGeneration: 3}}
	origin := seam.AcceptedOrigin{Kind: "local-gui", AttachmentCoordinate: seam.AttachmentCoordinate{ConversationID: "conversation", Endpoint: seam.SurfaceEndpoint{EndpointID: "endpoint", PrincipalID: "principal"}}}
	if err := admitDispatchIntent(dispatchIntent{OperationID: string(accepted.OperationID), Accepted: accepted, Origin: origin}); err != nil {
		t.Fatal(err)
	}
	RecordToolStarted(accepted.OperationID, "tool")
	usageSource.mu.Lock()
	previous := usageSource.source
	usageSource.source = jobSourceUsageFixture{seam.UsageAttemptView{Attribution: seam.UsageAttribution{AttemptID: "attempt-later-source", OperationID: accepted.OperationID,
		SelectedBinding: choice, Metadata: metadata, CredentialReferenceID: "credential", CredentialGeneration: 3}}}
	usageSource.mu.Unlock()
	t.Cleanup(func() {
		usageSource.mu.Lock()
		usageSource.source = previous
		usageSource.mu.Unlock()
		ForgetOperation(accepted.OperationID)
		journal.mu.Lock()
		delete(journal.intents, string(accepted.OperationID))
		journal.mu.Unlock()
	})
	producer := seam.JobProducer{PrincipalID: "principal", OperationID: accepted.OperationID, UsageAttemptID: "attempt-later-source", ToolCallID: "tool",
		ConversationID: "conversation", StandingAgentID: "agent", ConfigRevision: accepted.ConfigRevision, Origin: &origin}
	_, parent, err := (&Store{}).qualifyJobProducer(ctx, producer)
	if err != nil {
		t.Fatalf("qualify legacy producer: %v", err)
	}
	if parent.Binding.CredentialSourceID != "" {
		t.Fatalf("later configuration invented historical credential source %q", parent.Binding.CredentialSourceID)
	}
}

func TestLegacyJobSourceRetainsKnownEvidenceWithoutSourceRow(t *testing.T) {
	selected := seam.BindingCoordinate{ModelBindingID: "binding", AccountID: "account", RouteInstanceID: "route", RouteTypeID: "type", RouteGeneration: 2, VendorModelID: "model", ExecutionMode: seam.ExecutionModeOrdinary}
	metadata := seam.UsageBindingMetadata{BillingLaneID: "payer"}
	accepted := seam.Accepted{SelectedBinding: selected, ProviderSnapshot: &seam.AcceptedProviderSnapshot{Metadata: metadata, CredentialReferenceID: "credential", CredentialGeneration: 3}}
	usage := seam.UsageAttribution{SelectedBinding: selected, Metadata: metadata, CredentialReferenceID: "credential", CredentialGeneration: 3}
	binding, err := legacyJobSourceBinding(accepted, usage)
	if err != nil || binding.CredentialSourceID != "" || binding.CredentialReferenceID != "credential" || binding.BillingLaneID != "payer" {
		t.Fatalf("legacy source evidence = %+v, %v", binding, err)
	}
	command := seam.WakeCreateCommand{InboxOrigin: "job", Binding: binding}
	if !validWakeSelection(command) {
		t.Fatal("job source without an unrecorded source row was refused")
	}
	item, err := prepareWakeInbox(seam.WorkProducerIdentity{}, command, seam.WakeAdmission{}, seam.ConversationCoordinate{})
	if err != nil || item.item.Send.ExpectedBinding == nil || item.item.Send.ExpectedBinding.BillingLaneID != "payer" || item.item.Send.ExpectedCredentialReference != "credential" {
		t.Fatalf("job inbox lost expected payer: %+v %v", item, err)
	}
	command.InboxOrigin = "wake"
	if validWakeSelection(command) {
		t.Fatal("non-job wake accepted an incomplete binding")
	}
	usage.Metadata.BillingLaneID = "other"
	usage.CredentialReferenceID = "usage-credential"
	usage.CredentialGeneration = 4
	usageBinding, err := legacyJobSourceBinding(accepted, usage)
	if err != nil || usageBinding.BillingLaneID != "other" || usageBinding.CredentialReferenceID != "usage-credential" {
		t.Fatalf("legacy usage authority was refused or replaced by the accepted snapshot: binding=%+v err=%v", usageBinding, err)
	}
	retained, live := seam.JobParent{Binding: binding}, seam.JobParent{Binding: binding}
	retained.Binding.CredentialSourceID = "retained-source"
	if !sameLiveJobParent(retained, live) || retained.Binding.CredentialSourceID != "retained-source" {
		t.Fatal("retained source was lost or rejected")
	}
	live.Binding.BillingLaneID = "other"
	if sameLiveJobParent(retained, live) {
		t.Fatal("different payer matched retained parent")
	}
}
