package conversation

import (
	"context"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/jeffpierce/gormlin/internal/homes"
	"github.com/jeffpierce/gormlin/internal/seam"
)

func TestJobResultWakeRestartClaimAndWithdrawal(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	h, err := homes.Open(root, nil)
	if err != nil {
		t.Fatal(err)
	}
	makeStore := func() *Store {
		s := NewStore(h, nil)
		if err := s.EnableTranscriptFiles(filepath.Join(root, "transcripts")); err != nil {
			t.Fatal(err)
		}
		return s
	}
	s := makeStore()
	coordinate, err := createRootWithTitleSource(ctx, "job-wake-agent", "Job", "manual")
	if err != nil {
		t.Fatal(err)
	}
	parent := seam.JobParent{Conversation: coordinate, Binding: seam.WorkBindingIntent{ModelBindingID: "binding", AccountID: "account", RouteInstanceID: "route", RouteTypeID: "type", CredentialReferenceID: "credential", CredentialSourceID: "source", BillingLaneID: "lane", VendorModelID: "model", ExecutionMode: seam.ExecutionModeOrdinary}}
	producer := seam.JobProducer{PrincipalID: "principal", OperationID: "operation", ConversationID: coordinate.ConversationID, StandingAgentID: coordinate.StandingAgentID}
	record := seam.JobResultOutboxRecord{ResultID: "result", Result: seam.JobTerminalResult{Source: seam.JobTarget{JobID: "job", JobAttemptID: "attempt"}, Parent: parent}}
	first, err := s.publishDurableJobResult(ctx, record, producer, parent, 1)
	if err != nil {
		t.Fatal(err)
	}
	oldFlight, oldFrames := processFlight, frameStore
	oldRollovers, oldOrder, oldBootstraps := hub.rollovers, hub.rolloverOrder, hub.bootstraps
	t.Cleanup(func() {
		processFlight, frameStore = oldFlight, oldFrames
		hub.rollovers, hub.rolloverOrder, hub.bootstraps = oldRollovers, oldOrder, oldBootstraps
	})
	restart := func() *Store {
		processFlight = &flightMemory{inbox: map[seam.OpaqueID]*inboxRecord{}, wakes: map[seam.OpaqueID]*wakeRecord{}}
		frameStore = &frameBook{byID: map[string][]seam.ConversationFrame{}, byKey: map[workFrameKey]seam.ConversationFrame{}}
		hub.rollovers, hub.rolloverOrder, hub.bootstraps = map[seam.OpaqueID]*rolloverRecord{}, nil, map[seam.OpaqueID]rolloverBootstrap{}
		return makeStore()
	}
	s = restart()
	replay, err := s.publishDurableJobResult(ctx, record, producer, parent, 2)
	if err != nil || !reflect.DeepEqual(first, replay) {
		t.Fatalf("replay=%+v original=%+v err=%v", replay, first, err)
	}
	items, err := s.PrepareInboxStart(ctx, coordinate.ConversationID)
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 1 || items[0].Send == nil || items[0].Send.ExpectedCredentialReference != "credential" ||
		items[0].Send.ExpectedBinding == nil || items[0].Send.ExpectedBinding.BillingLaneID != "lane" {
		t.Fatalf("recovered job wake lost original credential or payer: %+v", items)
	}
	ids := make([]seam.OpaqueID, 0, len(items))
	for _, item := range items {
		ids = append(ids, item.ItemID)
	}
	if err = s.claimInboxStart(ctx, seam.SendCommand{ConversationID: coordinate.ConversationID, InboxItems: ids, InboxBatch: items, Input: seam.InboxContent(items)}, "claim-op"); err != nil {
		t.Fatal(err)
	}
	s = restart()
	// A wake already claimed into a turn is done: publishing it again is not an error.
	if _, err = s.publishDurableJobResult(ctx, record, producer, parent, 2); err != nil {
		t.Fatalf("claimed wake: %v", err)
	}
	record.ResultID = "other-result"
	record.Result.Source.JobID = "other-job"
	other, err := s.publishDurableJobResult(ctx, record, producer, parent, 1)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.EditInbox(ctx, seam.InboxMutation{AttachmentCoordinate: seam.AttachmentCoordinate{ConversationID: coordinate.ConversationID}, ItemID: other.Wake.WorkOriginID, ExpectedRevision: 1}, true); err != nil {
		t.Fatal(err)
	}
	s = restart()
	// A wake the operator withdrew is done too.
	if _, err = s.publishDurableJobResult(ctx, record, producer, parent, 1); err != nil {
		t.Fatalf("withdrawn wake: %v", err)
	}
	record.ResultID = "rollover-result"
	record.Result.Source.JobID = "rollover-job"
	before, err := s.publishDurableJobResult(ctx, record, producer, parent, 1)
	if err != nil {
		t.Fatal(err)
	}
	rollID := seam.NewOpaqueID()
	start := seam.ContextRolloverStart{CommandID: rollID, ExpectedHeadID: coordinate.HeadID, ExpectedGeneration: coordinate.Generation}
	view := seam.ContextRollover{CommandID: rollID, Phase: "handoff_ready", Predecessor: coordinate, Bootstrap: "handoff"}
	hub.mu.Lock()
	hub.rollovers[rollID] = &rolloverRecord{view: view, start: start}
	hub.rolloverOrder = append(hub.rolloverOrder, rollID)
	hub.mu.Unlock()
	rolled, err := s.CommitContextRollover(ctx, rollID)
	if err != nil || rolled.Successor == nil {
		t.Fatalf("rollover: %+v %v", rolled, err)
	}
	s = restart()
	after, err := s.publishDurableJobResult(ctx, record, producer, parent, 3)
	if err != nil || !reflect.DeepEqual(after, before) {
		t.Fatalf("rollover replay changed receipt: %+v %v", after, err)
	}
	item, found := s.ReadInboxItem(before.Wake.WorkOriginID)
	if !found || item.ConversationID != rolled.Successor.ConversationID {
		t.Fatalf("wake not rehomed to exact successor: %+v", item)
	}
	_, err = s.PrepareInboxTurn(ctx, seam.LiveControlTarget{OperationID: seam.NewOpaqueID(), Conversation: *rolled.Successor}, 0)
	if err != nil {
		t.Fatal(err)
	}
	s = restart()
	if _, err = s.publishDurableJobResult(ctx, record, producer, parent, 3); err != nil {
		t.Fatalf("successor tool-round claim: %v", err)
	}

}
