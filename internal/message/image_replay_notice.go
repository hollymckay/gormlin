package message

import (
	"context"
	"log/slog"
	"time"

	"github.com/jeffpierce/gormlin/internal/seam"
)

// The notice is presentation evidence, never model input. It is fixed text so
// the page and the log name the same condition; the counts are in the log line.
const (
	imageReplayNoticeCode    = "NOTICE-IMAGE-REPLAY-LIMIT"
	imageReplayNoticeMessage = "Earlier images in this conversation are no longer sent to the model. " +
		"One request carries at most 32 images (18 MiB), so Gormlin sends the most recent ones and " +
		"replaces older ones with a placeholder. Every image stays in the saved conversation."
)

// noticeImageReplayLimit records the visible replay-limit notice once per
// conversation, anchored to the operation that first omitted images.
func (a *Authority) noticeImageReplayLimit(ctx context.Context, req seam.DispatchRequest, log *slog.Logger) (state, reason string, cause error) {
	return a.noticeImageOnce(ctx, req, log, imageReplayNoticeCode, imageReplayNoticeMessage)
}

// noticeImageOnce records one image notice per conversation and exact
// message, anchored to the operation that first met the condition. It returns
// the notice state for the caller's receipt; failure to record never
// blocks the request.
func (a *Authority) noticeImageOnce(ctx context.Context, req seam.DispatchRequest, log *slog.Logger, code, message string) (state, reason string, cause error) {
	store, ok := a.store.(seam.ConversationNoticeStore)
	if !ok {
		return "not_shown", "notice_store_unavailable", nil
	}
	coord, source, ok := a.imageNoticeCoordinate(req)
	if !ok {
		return "not_shown", "no_page_endpoint", nil
	}
	noticeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
	defer cancel()
	notices, err := store.ListConversationNotices(noticeCtx, coord)
	if err != nil {
		return "not_shown", "notice_list_failed", err
	}
	for _, notice := range notices {
		if notice.Code == code && notice.Message == message {
			log.Debug("message: image notice already shown", "notice_id", notice.NoticeID, "notice_code", code,
				"anchor_operation_id", notice.AnchorOperationID)
			return "already_shown", "", nil
		}
	}
	recorded, err := store.RecordConversationNotice(noticeCtx, coord, seam.ConversationNotice{
		Code: code, Message: message, AnchorOperationID: req.Command.OperationID,
		// The generation this turn ends in, so the notice folds only after a later turn has ended.
		Generation: int64(req.Command.ExpectedConversationGeneration) + 1,
	}, seam.NewOpaqueID())
	if err != nil {
		return "not_shown", "notice_record_failed", err
	}
	log.Info("message: image notice shown", "notice_id", recorded.NoticeID,
		"notice_code", code, "coordinate_source", source)
	return "shown", "", nil
}

// imageNoticeCoordinate names where the conversation is shown. A page origin
// carries its endpoint; a goal, work, or other run without one falls back to
// the page that owns the conversation's inbox, when the host knows it.
func (a *Authority) imageNoticeCoordinate(req seam.DispatchRequest) (seam.AttachmentCoordinate, string, bool) {
	if origin := req.Command.Origin; origin != nil {
		coord := origin.AttachmentCoordinate
		coord.ConversationID = req.Command.ConversationID
		return coord, "origin", true
	}
	a.mu.Lock()
	owner, known := a.inboxOwners[req.Command.ConversationID]
	a.mu.Unlock()
	if known {
		owner.ConversationID = req.Command.ConversationID
		return owner, "inbox_owner", true
	}
	return seam.AttachmentCoordinate{}, "", false
}
