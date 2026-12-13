package conversation

import (
	"context"
	"errors"
	"fmt"
	"sort"

	"github.com/jeffpierce/gormlin/internal/seam"
)

// prepareWakeInbox validates and constructs the item without making it visible.
func prepareWakeInbox(producer seam.WorkProducerIdentity, cmd seam.WakeCreateCommand, wake seam.WakeAdmission, coordinate seam.ConversationCoordinate) (*inboxRecord, error) {
	origin, source := cmd.InboxOrigin, cmd.InboxSourceRef
	if origin == "" {
		origin = "wake"
	}
	goalProducer := origin == "goal" && source != "" &&
		(producer.Kind == GoalCommandWorkProducerKind || producer.Kind == MessageWorkProducerKind)
	if origin != "agent" && origin != "job" && origin != "wake" && origin != seam.InboxOriginDAGHold && !goalProducer && !(origin == "operator" && producer.Kind == "review.feedback") {
		return nil, admissionProtocol("inbox_origin", "Invalid producer inbox origin.")
	}
	if cmd.InboxChildResult != nil && (origin != "agent" || cmd.InboxChildResult.Kind != seam.InboxChildResultV1 || cmd.InboxChildResult.ResultID == "") {
		return nil, admissionProtocol("inbox_child_result", "Only an agent wake may declare a child result, of a known kind and with its result id.")
	}
	if source == "" {
		source = fmt.Sprintf("%s %s", producer.Kind, producer.ResourceID)
	}
	send := seam.SendCommand{Envelope: seam.Envelope{SchemaVersion: seam.SchemaSendCommand}, CommandID: wake.CommandID,
		StandingAgentID: coordinate.StandingAgentID, ConversationID: coordinate.ConversationID, ConversationHeadID: coordinate.HeadID,
		ExpectedConversationGeneration: int(coordinate.Generation), MessageID: seam.NewOpaqueID(), MessageGeneration: seam.FirstMessageGeneration,
		Input: cmd.Input, Stream: true, ModelBindingID: cmd.Binding.ModelBindingID, ExecutionMode: cmd.Binding.ExecutionMode}
	if cmd.RouteModel != nil {
		choice := cmd.RouteModel.RouteModelIntent
		send.RouteModel = &choice
		send.ModelBindingID = ""
		send.ExecutionMode = choice.ExecutionMode
	} else if origin == "job" {
		binding := cmd.Binding
		send.ExpectedCredentialReference = binding.CredentialReferenceID
		send.ExpectedBinding = &seam.BindingIntent{ModelBindingID: binding.ModelBindingID, AccountID: binding.AccountID,
			RouteInstanceID: binding.RouteInstanceID, RouteTypeID: binding.RouteTypeID, VendorModelID: binding.VendorModelID,
			ExecutionMode: binding.ExecutionMode, BillingLaneID: binding.BillingLaneID}
	}
	item := seam.InboxItem{ItemID: wake.WorkOriginID, ConversationID: coordinate.ConversationID, Origin: origin, SourceRef: source, ChildResult: cmd.InboxChildResult,
		DAGHold: cmd.InboxDAGHold, AgentMessage: cmd.InboxAgentMessage, Content: cmd.Input, State: "pending", Revision: 1, CreatedAt: wake.CreatedAt, Send: &send}
	return &inboxRecord{item: item, principal: producer.PrincipalID}, nil
}

// publishWakeInbox is called under f.mu after every fallible admission step.
func (s *Store) publishWakeInbox(ctx context.Context, f *flightMemory, producer seam.WorkProducerIdentity, cmd seam.WakeCreateCommand, wake seam.WakeAdmission, record *inboxRecord) {
	sequence := record.item.ArrivalSequence
	f.inbox[wake.WorkOriginID] = record
	notifyStateContext(ctx, seam.StateTopicConversationInbox, string(record.item.ConversationID), 0)
	s.log.Info("conversation.inbox.wake_queued", "module", "conversation", "item_id", wake.WorkOriginID, "conversation_id", record.item.ConversationID,
		"origin", record.item.Origin, "producer_kind", producer.Kind, "arrival_sequence", sequence, "child_result_marker", cmd.InboxChildResult != nil)
}

// ListPendingInboxOwners activates conversations through the current host endpoint.
// The producer item keeps its own identity; no UI attachment owns its lifetime.
func (s *Store) ListPendingInboxOwners(ctx context.Context, endpoint seam.SurfaceEndpoint) ([]seam.AttachmentCoordinate, error) {
	f := s.flight()
	f.mu.Lock()
	seen := map[seam.OpaqueID]bool{}
	for _, r := range f.inbox {
		if r.item.State == "pending" || r.item.State == "preparing" {
			if r.item.IsHostImageNote() {
				continue
			}
			seen[r.item.ConversationID] = true
		}
	}
	f.mu.Unlock()
	ids := make([]seam.OpaqueID, 0, len(seen))
	for id := range seen {
		ids = append(ids, id)
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
	owners := make([]seam.AttachmentCoordinate, 0, len(ids))
	var failures []error
	for _, id := range ids {
		a, e := openAttachment(ctx, endpoint, id)
		if e != nil {
			failures = append(failures, fmt.Errorf("activate inbox conversation %s: %w", id, e))
			continue
		}
		owners = append(owners, seam.AttachmentCoordinate{Endpoint: endpoint, AttachmentID: a.AttachmentID, AttachmentRevision: a.Revision, ConversationID: id})
	}
	return owners, errors.Join(failures...)
}

func (s *Store) ReadInboxWake(ctx context.Context, producer *WorkProducer, origin seam.OpaqueID) (seam.InboxDelivery, error) {
	if err := producer.validFor(s); err != nil {
		return seam.InboxDelivery{}, err
	}
	return readInboxWake(ctx, producer, origin, s.transcriptFiles)
}

func readInboxWake(ctx context.Context, producer *WorkProducer, origin seam.OpaqueID, fileStores ...*TranscriptFiles) (out seam.InboxDelivery, err error) {
	if producer == nil || producer.store == nil {
		return out, producerUnavailable("producer_capability_invalid")
	}
	if err = producer.validFor(producer.store); err != nil {
		return out, err
	}
	view, err := (&WorkDispatch{store: producer.store, producer: producer, command: seam.WorkDispatchCommand{WorkOriginID: origin}}).loadOrigin(ctx)
	if err != nil {
		return out, err
	}
	if view.kind != "wake" {
		return out, conversationMissing("inbox_origin_kind")
	}
	f := producer.store.flight()
	f.mu.Lock()
	rec := f.inbox[origin]
	if rec == nil {
		f.mu.Unlock()
		return out, conversationMissing("inbox_item_missing")
	}
	if rec.rehome != nil {
		status := inboxRehomeStatus(rec.rehome)
		f.mu.Unlock()
		return out, status
	}
	out.Item = rec.item
	f.mu.Unlock()
	if out.Item.State == "pending" && rolloverSettlementPending(view.target.ConversationID, out.Item.ConversationID) {
		return seam.InboxDelivery{}, workRolloverSettlementRetry()
	}
	if out.Item.ConversationID != view.target.ConversationID {
		_, chain, resolveErr := inboxDestination(ctx, view.target)
		if resolveErr != nil {
			return out, resolveErr
		}
		if _, qualified := chain[out.Item.ConversationID]; !qualified {
			return out, admissionProtocol("inbox_rollover_destination", "The inbox item is outside its source's committed conversation chain.")
		}
	}
	if out.Item.OperationID == "" {
		return out, nil
	}
	// A preparing claim is not a provider acceptance. Report acceptance only
	// when the operation is still known to this process.
	accepted, _, acceptErr := readAcceptedDispatch(ctx, out.Item.OperationID)
	if acceptErr != nil {
		producer.store.log.Debug("conversation.inbox.wake_acceptance_read_failed", "module", "conversation", "item_id", origin,
			"operation_id", out.Item.OperationID, "state", out.Item.State, "cause", acceptErr.Error())
		return out, nil
	}
	if accepted.ConversationID != out.Item.ConversationID {
		return out, admissionProtocol("inbox_accepted_association", "The inbox operation acceptance does not match its item.")
	}
	out.Accepted = &accepted
	out.Result, err = readAcceptedOperationResult(ctx, accepted, 0, fileStores...)
	return out, err
}
