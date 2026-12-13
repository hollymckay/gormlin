package conversation

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"time"

	"github.com/jeffpierce/gormlin/internal/seam"
)

func inboxHasContent(content seam.Content) bool {
	for _, block := range content.Blocks {
		if block.Type == seam.ContentBlockImage || block.Type == seam.ContentBlockDocument || (block.Type == seam.ContentBlockText && strings.TrimSpace(block.Text) != "") {
			return true
		}
	}
	return false
}

// The attachment can be refreshed and the captured interrupt target is kept
// from the first attempt. Effect-bearing input and payer/route selection may
// not change when an item identity is retried.
func inboxRequestIdentity(cmd seam.InboxSubmit) ([]byte, error) {
	if cmd.ExactTarget {
		// A replay uses the original selection even if the running turn changed.
		cmd.FallbackBinding = nil
	}
	return json.Marshal(struct {
		Principal       seam.OpaqueID           `json:"principal"`
		Mode            string                  `json:"mode"`
		Content         seam.Content            `json:"content"`
		RouteModel      *seam.RouteModelIntent  `json:"route_model"`
		FallbackBinding *seam.BindingCoordinate `json:"fallback_binding"`
		HostSourceRef   string                  `json:"host_source_ref"`
	}{cmd.Endpoint.PrincipalID, cmd.Mode, cmd.Content, cmd.RouteModel, cmd.FallbackBinding, cmd.HostSourceRef})
}

func (s *Store) SubmitInbox(ctx context.Context, cmd seam.InboxSubmit) (seam.InboxItem, error) {
	ctx, flushNotifications := stateNotificationScope(ctx)
	defer flushNotifications()
	if cmd.ItemID == "" || !inboxHasContent(cmd.Content) {
		return seam.InboxItem{}, admissionProtocol("inbox_empty", "Add a message or attachment before sending.")
	}
	if cmd.Mode != "accumulate" && cmd.Mode != "interrupt" {
		return seam.InboxItem{}, admissionProtocol("inbox_mode", "Unknown inbox delivery mode.")
	}
	if (!cmd.HostAuthored && cmd.HostSourceRef != "") || len(cmd.HostSourceRef) > 512 || strings.ContainsAny(cmd.HostSourceRef, "\\r\\n") {
		return seam.InboxItem{}, admissionProtocol("inbox_host_source", "The host inbox source reference is invalid.")
	}
	identity, err := inboxRequestIdentity(cmd)
	if err != nil {
		return seam.InboxItem{}, err
	}
	f := s.flight()
	var reserved *inboxSubmissionAttempt
	if cmd.ExactTarget && cmd.Mode == "interrupt" {
		if err := s.checkExactInboxTarget(ctx, &cmd); err != nil {
			return seam.InboxItem{}, err
		}
		var remember bool
		reserved, remember, err = s.reserveInterruptSubmission(ctx, &cmd, identity)
		if err != nil {
			s.log.Info("conversation.inbox.interrupt_reservation_refused", "module", "conversation", "conversation_id", cmd.ConversationID, "item_id", cmd.ItemID, "cause", err.Error())
			return seam.InboxItem{}, err
		}
		if reserved != nil {
			defer func() { s.releaseInterruptSubmission(reserved, remember) }()
			signalled, signalErr := s.signalReservedInterrupt(ctx, &cmd, reserved)
			if signalErr != nil {
				return seam.InboxItem{}, signalErr
			}
			remember = remember || signalled
		}
	}
	lease, err := s.homes.ConversationLifecycle().Acquire(ctx, string(cmd.ConversationID))
	if err != nil {
		return seam.InboxItem{}, err
	}
	defer lease.Release()
	if rolloverSettlementPending(cmd.ConversationID) {
		return seam.InboxItem{}, inboxRehomePending()
	}
	rollover, err := s.ReadContextSuccessor(ctx, cmd.ConversationID)
	if err != nil {
		return seam.InboxItem{}, err
	}
	if rollover.Phase == "committed" && rollover.Successor != nil && rollover.Successor.ConversationID != "" && rollover.Successor.ConversationID != cmd.ConversationID {
		if cmd.ExactTarget {
			return seam.InboxItem{}, admissionConflict("inbox_context_ended", "This conversation has ended. Open the new conversation to send your message.")
		}
		return seam.InboxItem{}, seam.ErrInboxSuccessorChanged
	}
	// The conversation is the admission authority. A moving head,
	// active operation, or attached UI revision does not invalidate a correction.
	coord, err := readCoordinate(ctx, cmd.ConversationID)
	if err != nil {
		return seam.InboxItem{}, err
	}
	if cmd.ExactTarget {
		if err := s.checkExactInboxTarget(ctx, &cmd); err != nil {
			return seam.InboxItem{}, err
		}
	}
	var retainedErr error
	if cmd.ExactTarget {
		retainedErr = s.checkRetainedInboxIdentity(cmd.ConversationID, cmd.ItemID)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if old, ok := f.inbox[cmd.ItemID]; ok {
		if old.rehome != nil {
			return seam.InboxItem{}, inboxRehomeStatus(old.rehome)
		}
		// The same item sent again is the item; a different message under the
		// same id is a client fault, refused rather than dropped.
		if old.item.ConversationID != cmd.ConversationID || len(old.requestIdentity) > 0 && !bytes.Equal(old.requestIdentity, identity) {
			return seam.InboxItem{}, inboxIdentityConflict()
		}
		return old.item, nil
	}
	if pending := f.inboxSubmissions[cmd.ItemID]; pending != nil && pending != reserved {
		if pending.interrupt != nil || pending.control != nil || pending.item.ConversationID != cmd.ConversationID {
			return seam.InboxItem{}, inboxIdentityConflict() // the id is another submission's
		}
		return s.finishInboxSubmission(ctx, f, pending) // the same item, still being queued
	}
	if retainedErr != nil {
		return seam.InboxItem{}, retainedErr
	}
	if reserved == nil && ((cmd.ExactTarget && cmd.Mode == "interrupt") || inboxIdentityTakenLocked(f, cmd.ItemID)) {
		return seam.InboxItem{}, inboxIdentityConflict()
	}
	sequence := f.nextInboxSequence()
	now := time.Now().UTC()
	operator := true
	origin := &seam.AcceptedOrigin{Kind: "local-gui", AttachmentCoordinate: cmd.AttachmentCoordinate}
	itemOrigin := seam.InboxOriginOperator
	sourceRef := ""
	if cmd.HostAuthored {
		operator, itemOrigin, sourceRef = false, seam.InboxOriginWake, "Host"
		if cmd.HostSourceRef != "" {
			sourceRef = cmd.HostSourceRef
		}
	}
	origin.InboxOperator = &operator
	command := seam.SendCommand{CommandID: cmd.ItemID, StandingAgentID: coord.StandingAgentID,
		ConversationID: coord.ConversationID, ConversationHeadID: coord.HeadID, ExpectedConversationGeneration: int(coord.Generation),
		MessageID: seam.NewOpaqueID(), MessageGeneration: seam.FirstMessageGeneration, Input: cmd.Content,
		RouteModel: cmd.RouteModel, Stream: true, Origin: origin}
	command.SchemaVersion = seam.SchemaSendCommand
	if cmd.FallbackBinding != nil {
		command.ModelBindingID = cmd.FallbackBinding.ModelBindingID
		command.ExecutionMode = cmd.FallbackBinding.ExecutionMode
	}
	if command.RouteModel == nil {
		command.RouteModel = cmd.FallbackRouteModel
	}
	if command.RouteModel != nil {
		command.ExecutionMode = command.RouteModel.ExecutionMode
		command.ModelBindingID = ""
	}
	item := seam.InboxItem{ItemID: cmd.ItemID, ConversationID: cmd.ConversationID, Origin: itemOrigin, SourceRef: sourceRef, InterruptOperationID: cmd.InterruptOperationID,
		Content: cmd.Content, State: "pending", Revision: 1, ArrivalSequence: sequence, CreatedAt: now, Send: &command}
	pending := &inboxSubmissionAttempt{item: item, principal: cmd.Endpoint.PrincipalID, mode: cmd.Mode, requestIdentity: identity}
	if f.inboxSubmissions == nil {
		f.inboxSubmissions = make(map[seam.OpaqueID]*inboxSubmissionAttempt)
	}
	if cmd.Mode == "interrupt" {
		// Send now: the running turn is cancelled (cmd.OnQueued) before the queue
		// line is written, and the write does not hold flight.mu.
		if reserved == nil {
			f.inboxSubmissions[cmd.ItemID] = pending
			defer delete(f.inboxSubmissions, cmd.ItemID)
		}
		return s.finishInterruptSubmission(ctx, f, pending, cmd.OnQueued)
	}
	f.inboxSubmissions[cmd.ItemID] = pending
	return s.finishInboxSubmission(ctx, f, pending)
}

func (s *Store) ListInbox(ctx context.Context, coord seam.AttachmentCoordinate) ([]seam.InboxItem, error) {
	f := s.flight()
	f.mu.Lock()
	defer f.mu.Unlock()
	rows := []*inboxRecord{}
	for _, r := range f.inbox {
		if r.item.ConversationID == coord.ConversationID {
			rows = append(rows, r)
		}
	}
	sortByArrival(rows)
	return itemsOf(rows), nil
}
