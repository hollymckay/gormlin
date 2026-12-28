package message

import (
	"context"
	"errors"
	"time"

	"github.com/jeffpierce/gormlin/internal/outcome"
	"github.com/jeffpierce/gormlin/internal/seam"
)

// noticeInboxRefusal says in the chat why queued input was refused before its
// turn began. Inbox sends discard Send's error events, and the page puts the
// person's text back into the message box, so the reason is recorded as a
// conversation notice anchored to the refused item: the fixed sentence of a
// named reason, else the refusal's own message, for input the person typed.
func (a *Authority) noticeInboxRefusal(coord seam.AttachmentCoordinate, ids []seam.OpaqueID, err error) {
	var typed seam.TypedError
	if !errors.As(err, &typed) || len(ids) == 0 {
		return
	}
	sentence, named := outcome.RefusalMessage(typed.UnderlyingCause.Reason)
	if !named {
		if _, mine := a.hostSentInbox(ids, nil); len(mine) == 0 || typed.Message == "" {
			return
		}
		sentence = "Your message was not sent and is back in the message box. " + typed.Message
	}
	if typed.UnderlyingCause.Reason == reasonImageInputNotAccepted && typed.Message != "" {
		sentence = typed.Message // the same refusal with the selected model named
	}
	log := a.log.With("module", "message", "conversation_id", coord.ConversationID, "item_id", ids[0],
		"item_count", len(ids), "code", typed.Code, "cause_type", typed.UnderlyingCause.Type,
		"cause_reason", typed.UnderlyingCause.Reason, "receipt", true)
	store, ok := a.store.(seam.ConversationNoticeStore)
	switch {
	case !ok:
		log.Warn("message: inbox input refused", "notice", "not_shown", "notice_reason", "notice_store_unavailable",
			"effect", "the input was refused and the chat could not be told why")
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	recorded, recordErr := store.RecordConversationNotice(ctx, coord, seam.ConversationNotice{
		Code: string(typed.Code), Message: sentence, AnchorOperationID: ids[0],
	}, ids[0])
	if recordErr != nil {
		log.Warn("message: inbox input refused", "notice", "not_shown", "notice_reason", "notice_record_failed",
			"notice_cause", recordErr, "effect", "the input was refused and the chat could not be told why")
		return
	}
	log.Info("message: inbox input refused", "notice", "shown", "notice_id", recorded.NoticeID)
}
