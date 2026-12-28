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
// conversation notice anchored to each message the person typed: the fixed
// sentence of a named reason, else the refusal's own message. Input of the
// host alone has one notice, and only for a named reason.
func (a *Authority) noticeInboxRefusal(coord seam.AttachmentCoordinate, ids []seam.OpaqueID, err error) {
	var typed seam.TypedError
	if !errors.As(err, &typed) || len(ids) == 0 {
		return
	}
	sentence, named := outcome.RefusalMessage(typed.UnderlyingCause.Reason)
	_, refused := a.hostSentInbox(ids, nil)
	if len(refused) == 0 && named {
		refused = ids[:1]
	}
	if !named {
		if typed.Message == "" {
			return
		}
		sentence = "Your message was not sent and is back in the message box. " + typed.Message
	}
	if typed.UnderlyingCause.Reason == reasonImageInputNotAccepted && typed.Message != "" {
		sentence = typed.Message // the same refusal with the selected model named
	}
	log := a.log.With("module", "message", "conversation_id", coord.ConversationID,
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
	for _, id := range refused {
		recorded, recordErr := store.RecordConversationNotice(ctx, coord, seam.ConversationNotice{
			Code: string(typed.Code), Message: sentence, AnchorOperationID: id,
		}, id)
		if recordErr != nil {
			log.Warn("message: inbox input refused", "item_id", id, "notice", "not_shown", "notice_reason", "notice_record_failed",
				"notice_cause", recordErr, "effect", "the input was refused and the chat could not be told why")
			continue
		}
		log.Info("message: inbox input refused", "item_id", id, "notice", "shown", "notice_id", recorded.NoticeID)
	}
}
