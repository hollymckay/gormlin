package bridge

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"

	"github.com/jeffpierce/gormlin/internal/seam"
)

const (
	SchemaNoticeRecord     = seam.SchemaNoticeRecord
	SchemaNoticeList       = seam.SchemaNoticeList
	SchemaInboxSubmit      = seam.SchemaInboxSubmit
	SchemaInboxEdit        = seam.SchemaInboxEdit
	SchemaInboxRemove      = seam.SchemaInboxRemove
	SchemaInboxList        = seam.SchemaInboxList
	SchemaConversationStop = seam.SchemaConversationStop
)

func init() {
	for _, schema := range []string{SchemaInboxSubmit, SchemaInboxEdit, SchemaInboxRemove, SchemaConversationStop, SchemaNoticeRecord} {
		schemaTable[KindCommand][schema] = struct{}{}
		schemaTable[KindReply][schema] = struct{}{}
	}
	schemaTable[KindQuery][SchemaInboxList] = struct{}{}
	schemaTable[KindReply][SchemaInboxList] = struct{}{}
	schemaTable[KindQuery][SchemaNoticeList] = struct{}{}
	schemaTable[KindReply][SchemaNoticeList] = struct{}{}
}

func isInboxSchema(schema string) bool {
	switch schema {
	case SchemaInboxSubmit, SchemaInboxEdit, SchemaInboxRemove, SchemaInboxList, SchemaConversationStop, SchemaNoticeRecord, SchemaNoticeList:
		return true
	}
	return false
}

// inboxAuthority is the message owner's side of the inbox. Reading, editing or
// removing a queued message starts nothing: a queued message is handed to a
// turn by the send that queued it or by the pump when the running turn ends.
type inboxAuthority interface {
	SubmitInbox(context.Context, seam.InboxSubmit) (seam.InboxItem, error)
	// StopConversation also names the operation it stopped and the intent it applied, for the reply and the stop receipt.
	StopConversation(ctx context.Context, coord seam.AttachmentCoordinate, intent seam.InboxStopIntent, asked seam.OpaqueID) (seam.CancelOutcome, seam.OpaqueID, seam.InboxStopIntent, error)
}

func conversationInboxRequest(ctx context.Context, env Envelope, deps Deps, log *slog.Logger) (any, error) {
	if env.SchemaVersion == SchemaNoticeRecord || env.SchemaVersion == SchemaNoticeList {
		return conversationNoticeRequest(ctx, env, deps)
	}
	store, ok := deps.Store.(seam.InboxStore)
	authority, live := deps.Authority.(inboxAuthority)
	if !ok || !live {
		return nil, errors.New("conversation inbox is unavailable")
	}
	decode := func(target any) error {
		if err := json.Unmarshal(env.Payload, target); err != nil {
			return seam.TypedError{Code: seam.CodeProtocolUnqualified, Message: "Malformed conversation inbox request."}
		}
		return nil
	}
	switch env.SchemaVersion {
	case SchemaInboxSubmit:
		var request seam.InboxSubmitRequest
		if err := decode(&request); err != nil {
			return nil, err
		}
		coord, err := resolveSendAttachment(ctx, deps, log, env.SchemaVersion, request.ConversationID, request.ItemID)
		if err != nil {
			return nil, err
		}
		item, err := authority.SubmitInbox(ctx, seam.InboxSubmit{AttachmentCoordinate: coord, ExactTarget: true,
			ItemID: request.ItemID, Content: request.Content, Mode: request.Mode, RouteModel: request.RouteModel})
		return seam.InboxItemReply{Item: item}, err
	case SchemaInboxList:
		var request seam.InboxListRequest
		if err := decode(&request); err != nil {
			return nil, err
		}
		request.Endpoint = *deps.Endpoint
		items, err := store.ListInbox(ctx, request.AttachmentCoordinate)
		return seam.InboxListReply{Items: items}, err
	case SchemaInboxEdit:
		var request seam.InboxMutation
		if err := decode(&request); err != nil {
			return nil, err
		}
		request.Endpoint = *deps.Endpoint
		item, err := store.EditInbox(ctx, request, false)
		return seam.InboxItemReply{Item: item}, err
	case SchemaInboxRemove:
		var request seam.InboxRemoveRequest
		if err := decode(&request); err != nil {
			return nil, err
		}
		coord, err := resolveSendAttachment(ctx, deps, log, env.SchemaVersion, request.ConversationID, request.ItemID)
		if err != nil {
			return nil, err
		}
		item, err := store.EditInbox(ctx, seam.InboxMutation{AttachmentCoordinate: coord, ItemID: request.ItemID}, true)
		return seam.InboxItemReply{Item: item}, err
	}

	return nil, errors.New("unsupported inbox request")
}

func conversationNoticeRequest(ctx context.Context, env Envelope, deps Deps) (any, error) {
	store, ok := deps.Store.(seam.ConversationNoticeStore)
	if !ok {
		return nil, errors.New("conversation notice history is unavailable")
	}
	var request seam.ConversationNoticeRecordRequest
	if err := json.Unmarshal(env.Payload, &request); err != nil {
		return nil, err
	}
	request.Endpoint = *deps.Endpoint
	if env.SchemaVersion == SchemaNoticeRecord {
		notice, err := store.RecordConversationNotice(ctx, request.AttachmentCoordinate, request.Notice, request.EventID)
		return seam.ConversationNoticeRecordReply{Notice: notice}, err
	}
	notices, err := store.ListConversationNotices(ctx, request.AttachmentCoordinate)
	return seam.ConversationNoticeListReply{Notices: notices}, err
}
