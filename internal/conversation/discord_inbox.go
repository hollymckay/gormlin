package conversation

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jeffpierce/gormlin/internal/seam"
)

// SubmitDiscordInbox admits one host-verified Discord event into the normal
// operator inbox. A redelivery of the same event remains bound to its original
// conversation after tab changes.
func (s *Store) SubmitDiscordInbox(ctx context.Context, admission seam.DiscordInboxAdmission) (seam.DiscordInboxReceipt, error) {
	return s.submitDiscordInbox(ctx, admission, seam.NewOpaqueID)
}

func (s *Store) submitDiscordInbox(ctx context.Context, admission seam.DiscordInboxAdmission, newID func() seam.OpaqueID) (seam.DiscordInboxReceipt, error) {
	ctx, flushNotifications := stateNotificationScope(ctx)
	defer flushNotifications()
	var out seam.DiscordInboxReceipt
	if err := validateDiscordAdmission(admission); err != nil {
		return out, err
	}
	// Freeze nested input and route values for exact retry evidence.
	raw, err := json.Marshal(admission)
	if err != nil {
		return out, err
	}
	var frozen seam.DiscordInboxAdmission
	if err = json.Unmarshal(raw, &frozen); err != nil {
		return out, err
	}
	frozen.Endpoint = admission.Endpoint
	admission = frozen
	identity, err := discordAdmissionIdentity(admission)
	if err != nil {
		return out, err
	}
	st := discordState
	sourceKey := [2]string{string(admission.Source.IntegrationID), admission.Source.EventID}
	st.mu.Lock()
	old, seen := st.sources[sourceKey]
	st.mu.Unlock()
	var lost *discordSource
	if seen {
		if old.attempt != nil {
			return s.finishDiscordInbox(ctx, admission, sourceKey, old.attempt)
		}
		if old.requestDigest != "" && old.pendingItem != nil {
			digest, digestErr := discordAttemptDigest(identity, *old.pendingItem)
			if digestErr != nil || digest != old.requestDigest {
				return out, inboxIdentityConflict()
			}
		} else if !old.rebuilt {
			return out, admissionConflict("discord_admission_pending", "This Discord event is still being admitted. Retry after it finishes.")
		}
		receipt, dupErr := s.readDiscordDuplicate(ctx, admission.Endpoint, old)
		if !errors.Is(dupErr, errDiscordItemLost) {
			return receipt, dupErr
		}
		if old.bot != admission.Source.BotID || old.operator != admission.Source.OperatorID || old.channel != admission.Source.DMChannelID {
			return out, inboxIdentityConflict()
		}
		// Nothing of the earlier admission survived. With its saved request it
		// is admitted again under the same item, in the same conversation;
		// without one it is admitted as the new event it now is.
		if old.pendingItem != nil && old.requestDigest != "" && old.pendingItem.ItemID == old.item && old.pendingItem.ConversationID == old.conversation &&
			old.pendingItem.Send != nil && old.pendingItem.Send.CommandID == old.item {
			digest, digestErr := discordAttemptDigest(identity, *old.pendingItem)
			if digestErr != nil || digest != old.requestDigest {
				return out, inboxIdentityConflict()
			}
			s.log.Info("conversation.discord.event_readmitted", "module", "conversation", "event_id", admission.Source.EventID,
				"integration_id", admission.Source.IntegrationID, "lost_item_id", old.item, "conversation_id", old.conversation)
			lost = &old
		}
	}
	var target seam.ConversationCoordinate
	if lost != nil {
		target, err = readCoordinate(ctx, lost.conversation)
	} else {
		target, err = discordTarget(ctx, admission)
	}
	if err != nil {
		s.log.Warn("conversation.discord.route_refused", "effect", "the Discord event is not delivered to a conversation", "module", "conversation", "event_id", admission.Source.EventID,
			"routed_by", discordRouteReason(admission.Source.RouteIntent), "cause", err.Error())
		return out, err
	}
	attachment, err := openAttachment(ctx, admission.Endpoint, target.ConversationID)
	if err != nil {
		return out, err
	}
	// Reserve the identity before thread or event facts can be written. An
	// unresolved reservation remains held after an attempted event write.
	f := s.flight()
	var itemID seam.OpaqueID
	var reservation *inboxSubmissionAttempt
	f.mu.Lock()
	for attempt := 0; attempt < 32; attempt++ {
		var candidate seam.OpaqueID
		if lost != nil {
			candidate = lost.item
		} else {
			candidate = newID()
		}
		if candidate == "" || inboxIdentityTakenLocked(f, candidate) {
			if lost != nil {
				break
			}
			continue
		}
		itemID = candidate
		reservation = &inboxSubmissionAttempt{item: seam.InboxItem{ItemID: itemID, ConversationID: target.ConversationID}}
		if f.inboxSubmissions == nil {
			f.inboxSubmissions = make(map[seam.OpaqueID]*inboxSubmissionAttempt)
		}
		f.inboxSubmissions[itemID] = reservation
		break
	}
	f.mu.Unlock()
	if reservation == nil {
		return out, inboxIdentityConflict()
	}
	source := discordSource{bot: admission.Source.BotID, operator: admission.Source.OperatorID,
		channel: admission.Source.DMChannelID, item: itemID, conversation: target.ConversationID,
		destination: seam.DiscordDestination{IntegrationID: admission.Source.IntegrationID, BotID: admission.Source.BotID, OperatorID: admission.Source.OperatorID, DMChannelID: admission.Source.DMChannelID, BindingRev: admission.Source.BindingRev, ConfigRev: admission.Source.ConfigRev}}
	if lost != nil {
		source.destination = lost.destination
	}
	st.mu.Lock()
	other, exists := st.sources[sourceKey]
	if !exists || (lost != nil && other.item == lost.item && other.rebuilt && other.attempt == nil) {
		st.sources[sourceKey] = source
		exists = false
	}
	st.mu.Unlock()
	if exists {
		f.mu.Lock()
		delete(f.inboxSubmissions, itemID)
		f.mu.Unlock()
		if other.attempt != nil {
			return s.finishDiscordInbox(ctx, admission, sourceKey, other.attempt)
		}
		if other.requestDigest == "" || other.pendingItem == nil {
			return out, admissionConflict("discord_admission_pending", "This Discord event is still being admitted. Retry after it finishes.")
		}
		digest, digestErr := discordAttemptDigest(identity, *other.pendingItem)
		if digestErr != nil || digest != other.requestDigest {
			return out, inboxIdentityConflict()
		}
		return s.readDiscordDuplicate(ctx, admission.Endpoint, other)
	}
	ready := false
	defer func() {
		if !ready {
			f.mu.Lock()
			if f.inboxSubmissions[itemID] == reservation {
				delete(f.inboxSubmissions, itemID)
			}
			f.mu.Unlock()
		}
		if !ready {
			st.mu.Lock()
			if current, ok := st.sources[sourceKey]; ok && current.item == itemID {
				if lost != nil {
					st.sources[sourceKey] = *lost
				} else {
					delete(st.sources, sourceKey)
				}
			}
			st.mu.Unlock()
		}
	}()
	if lost == nil && admission.Source.RouteIntent != nil && admission.Source.RouteIntent.RemoteThreadID != "" {
		if err = bindDiscordThreadContext(ctx, admission.Source, target, attachment); err != nil {
			return out, err
		}
	}
	coord := seam.AttachmentCoordinate{Endpoint: admission.Endpoint, AttachmentID: attachment.AttachmentID,
		AttachmentRevision: attachment.Revision, ConversationID: target.ConversationID}
	now := time.Now().UTC()
	command := seam.SendCommand{Envelope: seam.Envelope{SchemaVersion: seam.SchemaSendCommand},
		CommandID: itemID, StandingAgentID: target.StandingAgentID, ConversationID: target.ConversationID,
		ConversationHeadID: target.HeadID, ExpectedConversationGeneration: int(target.Generation),
		MessageID: seam.NewOpaqueID(), MessageGeneration: seam.FirstMessageGeneration,
		Input: admission.Content, Stream: true, Origin: &seam.AcceptedOrigin{AttachmentCoordinate: coord, Kind: "local-gui", Transport: "discord"}}
	// The event is recorded in the conversation's transcript before its item
	// is queued, so a failed write queues nothing.
	outputStart, err := discordFramesHead(ctx, target.ConversationID)
	if err != nil {
		return out, err
	}
	if lost != nil && lost.outputPinned {
		outputStart = lost.outputStart
	}
	f.mu.Lock()
	if f.inboxSubmissions[itemID] != reservation || f.inbox[itemID] != nil || f.rehomeAttempts[itemID] != nil || f.wakes[itemID] != nil || f.live[itemID] != nil {
		f.mu.Unlock()
		return out, inboxIdentityConflict()
	}
	sequence := f.nextInboxSequence()
	f.mu.Unlock()
	item := seam.InboxItem{ItemID: itemID, ConversationID: target.ConversationID, Origin: "operator", Transport: "discord",
		SourceRef: "Discord DM", Content: admission.Content, State: "pending", Revision: 1,
		ArrivalSequence: sequence, CreatedAt: now, Send: &command}
	if lost != nil {
		item = *lost.pendingItem
	}
	digest, err := discordAttemptDigest(identity, item)
	if err != nil {
		return out, err
	}
	event := discordEventLine{IntegrationID: admission.Source.IntegrationID, EventID: admission.Source.EventID,
		BotID: admission.Source.BotID, OperatorID: admission.Source.OperatorID, DMChannelID: admission.Source.DMChannelID,
		ItemID: itemID, OutputStart: outputStart, Destination: &source.destination, RequestDigest: digest, PendingItem: &item,
		PendingSend: item.Send, PendingOrigin: discordItemOrigin(item), PendingEndpoint: discordItemEndpoint(item)}
	attempt := &discordInboxAttempt{identity: identity, target: target, attachment: attachment, item: item, event: event, reservation: reservation, eventDone: lost != nil}
	st.mu.Lock()
	source.outputStart, source.outputPinned = outputStart, true
	source.requestDigest, source.pendingItem = digest, &item
	source.attempt = attempt
	st.sources[sourceKey] = source
	st.mu.Unlock()
	ready = true
	return s.finishDiscordInbox(ctx, admission, sourceKey, attempt)
}

func validateDiscordAdmission(a seam.DiscordInboxAdmission) error {
	s := a.Source
	if s.IntegrationID == "" || s.EventID == "" || s.BotID == "" || s.OperatorID == "" || s.DMChannelID == "" ||
		s.BindingRev < 1 || s.ConfigRev < 1 || len(s.EventID) > 128 || !inboxHasContent(a.Content) {
		return admissionProtocol("discord_event_invalid", "The Discord event is missing required host-verified identity or content.")
	}
	if len(a.Content.Blocks) > 64 {
		return admissionProtocol("discord_content_limit", "This Discord message has too many content blocks.")
	}
	return nil
}

// errDiscordItemLost marks a rebuilt event whose inbox item is nowhere: not in
// the inbox and not in a committed message of the conversation.
var errDiscordItemLost = errors.New("conversation: Discord source mapping points at an inbox item that no longer exists")

func (s *Store) readDiscordDuplicate(ctx context.Context, endpoint seam.SurfaceEndpoint, source discordSource) (seam.DiscordInboxReceipt, error) {
	var out seam.DiscordInboxReceipt
	target, err := readCoordinate(ctx, source.conversation)
	if err != nil {
		return out, err
	}
	attachment, err := openAttachment(ctx, endpoint, target.ConversationID)
	if err != nil {
		return out, err
	}
	item, ok := s.ReadInboxItem(source.item)
	if ok && (item.ConversationID != source.conversation || item.Transport != "discord" || item.Send == nil || item.Send.CommandID != source.item) {
		return out, inboxIdentityConflict()
	}
	if !ok && source.rebuilt && s.transcriptFiles != nil {
		// The item was committed by an earlier process; its message keeps it.
		var lookupErr error
		if item, ok, lookupErr = s.transcriptFiles.committedInboxItem(ctx, string(source.conversation), source.item); lookupErr != nil {
			return out, lookupErr
		}
	}
	if !ok && source.rebuilt {
		return out, errDiscordItemLost
	}
	if !ok {
		return out, fmt.Errorf("conversation: Discord source mapping points at an inbox item that is gone")
	}
	return seam.DiscordInboxReceipt{Item: item, Conversation: target, Attachment: attachment, Duplicate: true}, nil
}
