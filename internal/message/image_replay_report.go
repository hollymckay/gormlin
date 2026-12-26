package message

import (
	"context"
	"log/slog"

	"github.com/jeffpierce/gormlin/internal/diag"
	"github.com/jeffpierce/gormlin/internal/seam"
)

// imageReplayReport carries one request's image decision from preparation to
// after dispatch. deferred marks a trim of history the adapter had not yet
// decided to replay: it is reported only if the adapter imported history.
type imageReplayReport struct {
	tally       imageTally
	deferred    bool
	computerUse computerUseScreenshotTrim
}

func (a *Authority) imageLog(req seam.DispatchRequest) *slog.Logger {
	log := a.log
	if log == nil {
		log = slog.Default()
	}
	return log.With("module", "message", "operation_id", req.Command.OperationID,
		"conversation_id", req.Command.ConversationID, "route_type", req.Binding.RouteTypeID,
		"model", req.Binding.VendorModelID)
}

func imageFields(t imageTally, decisionPoint string) []any {
	return []any{"decision_point", decisionPoint, "sent_objects", t.sentObjects, "sent_bytes", t.sentBytes,
		"newest_message_images", t.pinnedImages, "tool_images_not_delivered", t.notDelivered,
		"limit_objects", requestImageLimit.objects, "limit_bytes", requestImageLimit.bytes}
}

func (a *Authority) observeComputerUseScreenshotTrim(ctx context.Context, req seam.DispatchRequest,
	report imageReplayReport, attemptID seam.OpaqueID) {
	trim := report.computerUse
	if trim.omitted == 0 {
		return
	}
	diag.Receipt(a.imageLog(req)).InfoContext(ctx, "message: computer_use screenshots trimmed",
		"attempt_id", attemptID, "decision", "trim_older_screenshots",
		"cause", "newer_computer_use_screenshot_retained", "kept", trim.kept,
		"omitted", trim.omitted, "omitted_bytes", trim.omittedBytes)
}

// observeRequestImages logs the image decision for one request. Omitting
// images the provider would otherwise receive is handled here, with nothing for
// the person to do: an Info receipt with the exact counts and a one-time
// visible notice. The first receipt of a conversation is written whatever the
// log floor; the same line on its later requests is plain Info, so a long chat
// does not fill the log. A notice that could not be saved is its own Warn. When the
// adapter does not replay history (a resumed native thread already holds it),
// a history-only trim changes nothing the provider sees, so it is Debug now
// and reported after dispatch only if the adapter imported history after all.
func (a *Authority) observeRequestImages(ctx context.Context, req seam.DispatchRequest, t imageTally, replaysHistory bool) imageReplayReport {
	log := a.imageLog(req)
	if t.omittedObjects == 0 {
		if t.sentObjects+t.notDelivered > 0 {
			log.Debug("message: request images prepared", imageFields(t, "context_assembly")...)
		}
		return imageReplayReport{}
	}
	if !replaysHistory && t.omittedCurrent == 0 {
		log.Debug("message: earlier images omitted from request", append(imageFields(t, "context_assembly"),
			"reason", "history_not_replayed", "image_replay_omitted_objects", t.omittedObjects,
			"omitted_bytes", t.omittedBytes, "history_replayed", false)...)
		return imageReplayReport{tally: t, deferred: true}
	}
	a.reportImageReplay(ctx, req, t, "context_assembly", log)
	return imageReplayReport{}
}

// observeImageReplayAfterDispatch reports a deferred history trim once the
// adapter has chosen its continuation: importing history sent the trimmed
// replay, so the user and the log are told; resuming did not.
func (a *Authority) observeImageReplayAfterDispatch(ctx context.Context, req seam.DispatchRequest, report imageReplayReport) {
	if !report.deferred {
		return
	}
	log := a.imageLog(req)
	if req.Continuation == nil || req.Continuation.Decision.Mode != seam.ContinuationImport {
		mode := ""
		if req.Continuation != nil {
			mode = req.Continuation.Decision.Mode
		}
		log.Debug("message: omitted history images were not replayed", "continuation_mode", mode,
			"image_replay_omitted_objects", report.tally.omittedObjects)
		return
	}
	a.reportImageReplay(ctx, req, report.tally, "continuation_import", log)
}

func (a *Authority) reportImageReplay(ctx context.Context, req seam.DispatchRequest, t imageTally, decisionPoint string, log *slog.Logger) {
	notice, noticeReason, noticeErr := a.noticeImageReplayLimit(ctx, req, log)
	fields := append(imageFields(t, decisionPoint), "receipt", true, "reason", "request_image_limit",
		"image_replay_omitted_objects", t.omittedObjects, "omitted_bytes", t.omittedBytes,
		"omitted_current_turn_objects", t.omittedCurrent, "durable_transcript", "unchanged",
		"notice", notice)
	if noticeReason != "" {
		fields = append(fields, "notice_reason", noticeReason)
	}
	if noticeErr != nil {
		// As text: Diagnostics shows only string values.
		cause := diag.ErrorText(noticeErr)
		fields = append(fields, "notice_cause", cause)
		log.Warn("message: the chat could not be told that earlier images are no longer sent", "receipt", true,
			"decision_point", decisionPoint, "cause", cause, "notice_reason", noticeReason,
			"effect", "the request went on without those images and the chat does not say so; the next such request tries the notice again")
	}
	_, repeat := a.imageOmissionLogged.LoadOrStore(req.Command.ConversationID, true)
	fields = append(fields, "repeat", repeat, "effect", "earlier images are left out of the provider request; the transcript is unchanged")
	if repeat {
		log.Info("message: earlier images omitted from request", fields...)
		return
	}
	diag.LogDurable(log, "message: earlier images omitted from request", fields...)
}
