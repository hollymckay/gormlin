package conversation

import (
	"context"
	"errors"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jeffpierce/gormlin/internal/seam"
)

// A steer is addressed by accepted operation/conversation plus
// principal. Mutable control-registration and inventory snapshots are evidence,
// never admission authority for an ordinary conversation inbox.
func (s *Store) SubmitInboxControl(ctx context.Context, req seam.LiveControlBegin) (out seam.InboxControlSubmission, err error) {
	ctx, flushNotifications := stateNotificationScope(ctx)
	defer flushNotifications()
	if req.CommandID == "" || req.Target.OperationID == "" || strings.TrimSpace(req.Text) == "" || !utf8.ValidString(req.Text) {
		return out, admissionProtocol("inbox_control_empty", "Steering needs an addressed operation and non-empty text.")
	}
	if req.Actor.Endpoint != nil {
		endpoint := *req.Actor.Endpoint
		req.Actor.Endpoint = &endpoint
	}
	if err = authorizeLiveControlActor(ctx, req.Actor); err != nil {
		return out, err
	}
	accepted, origin, err := readAcceptedDispatch(ctx, req.Target.OperationID)
	if err != nil {
		return out, err
	}
	principal := req.Actor.PrincipalID
	endpoint := origin.Endpoint
	if req.Actor.Endpoint != nil {
		endpoint = *req.Actor.Endpoint
	} else {
		_, actorOrigin, e := readAcceptedDispatch(ctx, req.Actor.OperationID)
		if e != nil {
			return out, e
		}
		endpoint = actorOrigin.Endpoint
	}
	if req.Actor.Endpoint != nil {
		lease, leaseErr := s.homes.ConversationLifecycle().Acquire(ctx, string(accepted.ConversationID))
		if leaseErr != nil {
			return out, leaseErr
		}
		defer lease.Release()
		if rolloverSettlementPending(accepted.ConversationID) {
			return out, inboxRehomePending()
		}
		if _, err = readCoordinate(ctx, accepted.ConversationID); err != nil {
			return out, err
		}
	}
	attachment, err := openAttachment(ctx, endpoint, accepted.ConversationID)
	if err != nil {
		return out, err
	}
	out.Owner = seam.AttachmentCoordinate{Endpoint: endpoint, AttachmentID: attachment.AttachmentID, AttachmentRevision: attachment.Revision, ConversationID: accepted.ConversationID}

	f := s.flight()
	f.mu.Lock()
	defer f.mu.Unlock()
	if old, loadErr := f.loadLiveLocked(req.Actor, req.CommandID); loadErr == nil {
		if f.inboxSubmissions[req.CommandID] != nil {
			return out, inboxIdentityConflict()
		}
		item := f.inbox[req.CommandID]
		if item == nil {
			return out, admissionProtocol("inbox_control_missing", "The steering input is no longer queued.")
		}
		original := old.OriginalActor
		if old.Action != req.Action || old.Target.OperationID != req.Target.OperationID || old.Text != req.Text ||
			original.PrincipalID != req.Actor.PrincipalID || original.OperationID != req.Actor.OperationID ||
			original.ToolCallID != req.Actor.ToolCallID || original.StandingAgentID != req.Actor.StandingAgentID ||
			(original.Endpoint == nil) != (req.Actor.Endpoint == nil) || item.principal != principal ||
			item.item.Send == nil || item.item.Send.CommandID != req.CommandID {
			return out, inboxIdentityConflict()
		}
		if item.rehome != nil {
			return out, inboxRehomeStatus(item.rehome)
		}
		if f.rehomeAttempts[req.CommandID] != nil {
			return out, inboxRehomeStatus(f.rehomeAttempts[req.CommandID])
		}
		out.Command, out.Item = old, item.item
		return out, nil
	} else if !errors.Is(loadErr, errNotFound) {
		return out, loadErr
	}
	if pending := f.inboxSubmissions[req.CommandID]; pending != nil && pending.control != nil {
		if !sameInboxControlRequest(pending.control.request, req) {
			return out, inboxIdentityConflict()
		}
		return s.finishInboxControlAttempt(ctx, f, pending, out)
	}
	if inboxIdentityTakenLocked(f, req.CommandID) {
		return out, inboxIdentityConflict()
	}
	sequence := f.nextInboxSequence()
	now := time.Now().UTC()
	item := req.SteerItem()
	cmd := seam.SendCommand{Envelope: seam.Envelope{SchemaVersion: seam.SchemaSendCommand}, CommandID: req.CommandID,
		StandingAgentID: accepted.StandingAgentID, ConversationID: accepted.ConversationID, ConversationHeadID: accepted.ConversationHeadID,
		ExpectedConversationGeneration: accepted.ExpectedConversationGeneration, MessageID: seam.NewOpaqueID(), MessageGeneration: seam.FirstMessageGeneration,
		Input: item.Content, Stream: true, ModelBindingID: accepted.SelectedBinding.ModelBindingID, ExecutionMode: accepted.SelectedBinding.ExecutionMode}
	if accepted.SelectedRouteModel != nil {
		choice := accepted.SelectedRouteModel.RouteModelIntent
		cmd.RouteModel = &choice
		cmd.ModelBindingID = ""
	}
	item.ConversationID, item.State, item.Revision = accepted.ConversationID, seam.InboxStatePending, 1
	item.ArrivalSequence, item.CreatedAt, item.Send = sequence, now, &cmd
	// The public control receipt keeps its read/history surface, while the
	// actual pending and delivery state lives in the common inbox.
	target := req.Target
	target.Origin = origin
	target.PrincipalID = principal
	target.Conversation = seam.ConversationCoordinate{ConversationID: accepted.ConversationID, StandingAgentID: accepted.StandingAgentID, HeadID: accepted.ConversationHeadID, Generation: accepted.ExpectedConversationGeneration}
	target.Binding = accepted.SelectedBinding
	target.OperationID = accepted.OperationID
	command := seam.LiveControlCommand{CommandID: req.CommandID, ReceiptID: seam.NewOpaqueID(), OperationID: seam.NewOpaqueID(), TraceID: seam.NewOpaqueID(),
		Actor: req.Actor, OriginalActor: req.Actor, Target: target, Action: seam.LiveControlSteer, Text: req.Text, State: seam.LiveControlQueued, CreatedAt: now, UpdatedAt: now}
	command.Result = &seam.LiveControlResult{State: seam.LiveControlQueued, Target: target, Reason: "conversation_inbox_pending", SteerDelivery: &seam.QueuedSteerDelivery{Mode: seam.SteerDeliveryQueuedBoundary, QueuedAt: now}}
	pending := &inboxSubmissionAttempt{item: item, principal: principal,
		control: &inboxControlAttempt{request: req, command: command}}
	if f.inboxSubmissions == nil {
		f.inboxSubmissions = make(map[seam.OpaqueID]*inboxSubmissionAttempt)
	}
	f.inboxSubmissions[req.CommandID] = pending
	return s.finishInboxControlAttempt(ctx, f, pending, out)
}
