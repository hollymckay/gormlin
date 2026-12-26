package message

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jeffpierce/gormlin/internal/providerruntime"
	"github.com/jeffpierce/gormlin/internal/seam"
)

func activateUsageBinding(t *testing.T, runtime *providerruntime.Registry, expected, next uint64, generation int, payer string, adapter *fakeAdapter) {
	t.Helper()
	binding := testBinding()
	binding.RouteGeneration = generation
	candidate, err := runtime.Prepare(next, []providerruntime.PreparedBinding{{
		Binding: binding, Metadata: seam.UsageBindingMetadata{VendorID: "vendor", AccountLabel: "Accepted account",
			BillingLaneID: payer, IntendedClass: "subscription", ConfiguredAuthSource: "subscription-oauth"},
		CredentialReference: "credential", CredentialGeneration: 1, ExpectedAuthClass: seam.AuthClassSubscriptionOAuth,
		Credential: fakeHandle{ref: "credential", gen: 1}, Adapter: adapter,
	}}, []providerruntime.ResourceOwner{{Key: providerruntime.ResourceKey{RouteInstanceID: binding.RouteInstanceID, Generation: generation},
		Close: func(context.Context) error { return nil }}})
	if err != nil {
		t.Fatal(err)
	}
	state, err := runtime.Activate(context.Background(), expected, candidate,
		func(context.Context, providerruntime.ActivationProposal) (providerruntime.CommitState, error) {
			return providerruntime.Committed, nil
		})
	if err != nil || state != providerruntime.Committed {
		t.Fatalf("activate: %s %v", state, err)
	}
}

// Regression for H184: this authority predates the newly activated binding.
// The same admitted operation must keep its accepted payer after replacement.
func TestActiveUsageAfterActivationPinsAcceptedPayer(t *testing.T) {
	ctx := context.Background()
	runtime := providerruntime.New(providerruntime.Options{})
	t.Cleanup(runtime.Close)
	var revision atomic.Int64
	revision.Store(169)
	store := newFakeStore()
	store.seed(seam.Conversation{ConversationID: "conversation", HeadID: "head", Generation: 1, StandingAgentID: seam.StandingAgentID})
	adapter := &fakeAdapter{bindingID: testBindingID, started: make(chan struct{}), release: make(chan struct{})}
	adapter.behavior = func(ctx context.Context, req seam.DispatchRequest, sink seam.StreamSink) (seam.DispatchOutcome, error) {
		err := sink.Emit(seam.StreamEvent{Sequence: 0, EventType: seam.StreamMessageCompleted, MessageID: req.Command.MessageID, Terminal: true})
		return seam.DispatchOutcome{TerminalEventType: seam.StreamMessageCompleted}, err
	}
	done := make(chan seam.OpaqueID, 1)
	a := New(Config{Runtime: runtime, Store: store, Classifier: fakeClassifier{},
		ReadConfigRevision: func(context.Context) (seam.ConfigRevision, error) {
			return seam.ConfigRevisionInt(revision.Load()), nil
		},
		OnTerminal: func(id seam.OpaqueID) { done <- id }})
	t.Cleanup(a.Close)
	activateUsageBinding(t, runtime, 0, 169, 1, "accepted-payer", adapter)
	view, err := a.ActiveUsage(ctx, seam.UsageFilter{}, testBindingID)
	if err != nil || view.SelectedBinding == nil || view.SelectedMetadata == nil || view.SelectedMetadata.BillingLaneID != "accepted-payer" {
		t.Fatalf("newly activated selection: %+v %v", view, err)
	}
	if adapter.callCount() != 0 || runtime.Diagnostics().Resources[0].LeaseCount != 0 {
		t.Fatal("usage observation acquired a lease or dispatched")
	}
	accepted, err := a.Send(ctx, newTestCommand("conversation", "head", 1), &fakeSink{})
	if err != nil || accepted.State != seam.AcceptanceAccepted {
		t.Fatalf("send: %+v %v", accepted, err)
	}
	select {
	case <-adapter.started:
	case <-time.After(5 * time.Second):
		t.Fatal("dispatch did not start")
	}
	activateUsageBinding(t, runtime, 169, 170, 2, "replacement-payer", adapter)
	revision.Store(170)
	for payer, want := range map[string]int{"accepted-payer": 1, "replacement-payer": 0} {
		view, err = a.ActiveUsage(ctx, seam.UsageFilter{BillingLaneID: payer}, testBindingID)
		if err != nil || view.ActiveOperations == nil || *view.ActiveOperations != want {
			t.Fatalf("payer %s: %+v %v", payer, view, err)
		}
		if view.SelectedMetadata.BillingLaneID != "replacement-payer" || view.SelectedBinding.RouteGeneration != 2 {
			t.Fatalf("current selection did not observe replacement: %+v", view)
		}
	}
	close(adapter.release)
	waitTerminal(t, done)
}
