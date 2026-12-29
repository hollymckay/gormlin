package bridge

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"

	"github.com/jeffpierce/gormlin/internal/seam"
)

const (
	BrowserActionNavigate           = "navigate"
	BrowserActionHome               = "home"
	BrowserActionBack               = "back"
	BrowserActionForward            = "forward"
	BrowserActionReload             = "reload"
	BrowserActionStop               = "stop"
	BrowserActionState              = "state"
	BrowserActionNewTab             = "new_tab"
	BrowserActionNewSecureTab       = "new_secure_tab"
	BrowserActionCloseTab           = "close_tab"
	BrowserActionSwitchTab          = "switch_tab"
	BrowserActionReopenClosedTab    = "reopen_closed_tab"
	BrowserActionSetTabPinned       = "set_tab_pinned"
	BrowserActionMoveTab            = "move_tab"
	BrowserActionBookmarkAdd        = "bookmark_add" // bookmark the active page, or keep its bookmark; never removes
	BrowserActionRecordAnswer       = "record_answer_ref"
	BrowserActionCloseAnswer        = "close_answer_ref"
	BrowserActionRetryHistory       = "retry_history"
	BrowserActionSaveAnswerPalace   = "save_answer_palace"
	BrowserActionAnswerPalaceState  = "answer_palace_state"
	BrowserActionPrepareAnswerPrime = "prepare_answer_prime"
	BrowserActionAnswerPrimeState   = "answer_prime_state"
)

var browserControlActions = map[seam.BrowserControlAction]struct{}{
	"retry_session_save": {}, "retry_secure_cookie_save": {}, "retry_close": {},
	BrowserActionNavigate: {}, BrowserActionHome: {}, BrowserActionBack: {}, BrowserActionForward: {},
	BrowserActionReload: {}, BrowserActionStop: {}, BrowserActionState: {},
	BrowserActionNewTab: {}, BrowserActionNewSecureTab: {}, BrowserActionCloseTab: {}, BrowserActionSwitchTab: {},
	seam.BrowserActionSetPrivateAgentAccess: {}, seam.BrowserActionSetPrivatePopupBlocking: {}, seam.BrowserActionAllowPrivatePopups: {},
	BrowserActionReopenClosedTab: {}, BrowserActionSetTabPinned: {}, BrowserActionMoveTab: {}, BrowserActionBookmarkAdd: {},
	BrowserActionRecordAnswer: {}, BrowserActionCloseAnswer: {}, BrowserActionRetryHistory: {},
	BrowserActionSaveAnswerPalace: {}, BrowserActionAnswerPalaceState: {},
	BrowserActionPrepareAnswerPrime: {}, BrowserActionAnswerPrimeState: {},
	"take_wheel": {}, "resume_agent": {}, "allow_agent": {}, "stop_agent": {},
	BrowserActionReloadHard: {}, BrowserActionCloseOtherTabs: {}, BrowserActionFind: {}, BrowserActionStopFind: {},
	BrowserActionDownloadOpen: {}, BrowserActionDownloadShow: {}, BrowserActionDownloadCancel: {}, BrowserActionDownloadClear: {},
	BrowserActionDownloadPause: {}, BrowserActionDownloadResume: {},
	BrowserActionPageZoomIn: {}, BrowserActionPageZoomOut: {}, BrowserActionPageZoomReset: {},
	BrowserActionBookmarkRemove: {}, BrowserActionHistoryRemove: {}, BrowserActionHistoryClear: {},
	BrowserActionPagePermissionAllowOnce: {}, BrowserActionPagePermissionAlways: {}, BrowserActionPagePermissionBlock: {},
	BrowserActionPagePermissionDismiss: {}, BrowserActionPagePermissionReconcile: {}, BrowserActionPagePermissionForget: {}, BrowserActionOpenLocationSettings: {},
	BrowserActionJSDialogAccept: {}, BrowserActionJSDialogDismiss: {},
}

type (
	BrowserControlEvent     = seam.BrowserControlEvent
	BrowserKeyboardShortcut = seam.BrowserKeyboardShortcut
	BrowserControlResult    = seam.BrowserControlResult
)

func (r *Router) routeBrowserControl(env Envelope, deps Deps, log *slog.Logger) {
	var cmd BrowserControlEvent
	if err := json.Unmarshal(env.Payload, &cmd); err != nil {
		r.replyError(env, seam.CodeProtocolUnqualified, "malformed browser.control payload: "+err.Error(), log)
		return
	}
	if _, ok := browserControlActions[cmd.Action]; !ok {
		r.replyError(env, seam.CodeProtocolUnqualified, "unknown browser control action: "+string(cmd.Action), log)
		return
	}
	if cmd.Action == BrowserActionNavigate && cmd.URL == "" {
		r.replyError(env, seam.CodeProtocolUnqualified, "browser navigate url is required", log)
		return
	}
	if (cmd.Action == BrowserActionCloseTab || cmd.Action == BrowserActionSwitchTab || cmd.Action == BrowserActionSetTabPinned || cmd.Action == BrowserActionMoveTab) && cmd.TabID == "" {
		r.replyError(env, seam.CodeProtocolUnqualified, "browser tab id is required", log)
		return
	}
	if cmd.Action == BrowserActionCloseOtherTabs && cmd.TabID == "" {
		r.replyError(env, seam.CodeProtocolUnqualified, "browser tab id is required", log)
		return
	}
	if (cmd.Action == BrowserActionDownloadOpen || cmd.Action == BrowserActionDownloadShow || cmd.Action == BrowserActionDownloadCancel || cmd.Action == BrowserActionDownloadPause || cmd.Action == BrowserActionDownloadResume) && cmd.DownloadID == nil {
		r.replyError(env, seam.CodeProtocolUnqualified, "browser download id is required", log)
		return
	}
	if (cmd.Action == BrowserActionBookmarkRemove || cmd.Action == BrowserActionHistoryRemove) && cmd.URL == "" {
		r.replyError(env, seam.CodeProtocolUnqualified, "browser "+string(cmd.Action)+" url is required", log)
		return
	}
	if pagePermissionAction(cmd.Action) && cmd.RequestID == "" {
		r.replyError(env, seam.CodeProtocolUnqualified, "browser page permission request id is required", log)
		return
	}
	if jsDialogAction(cmd.Action) && cmd.RequestID == "" {
		r.replyError(env, seam.CodeProtocolUnqualified, "browser dialog request id is required", log)
		return
	}
	if cmd.Action == BrowserActionMoveTab && cmd.ToIndex == nil {
		r.replyError(env, seam.CodeProtocolUnqualified, "browser tab destination index is required", log)
		return
	}
	if cmd.Action == seam.BrowserActionSetPrivateAgentAccess && (cmd.TabID == "" || cmd.AgentReadable == nil) {
		r.replyError(env, seam.CodeProtocolUnqualified, "private tab id and agent access value are required", log)
		return
	}
	if cmd.Action == seam.BrowserActionSetPrivatePopupBlocking && (cmd.TabID == "" || cmd.BlockPopupsInPrivateTabs == nil) {
		r.replyError(env, seam.CodeProtocolUnqualified, "private tab id and popup blocking value are required", log)
		return
	}
	if cmd.Action == seam.BrowserActionAllowPrivatePopups && cmd.TabID == "" {
		r.replyError(env, seam.CodeProtocolUnqualified, "private tab id is required", log)
		return
	}
	if cmd.Action == BrowserActionSetTabPinned && cmd.Pinned == nil {
		r.replyError(env, seam.CodeProtocolUnqualified, "browser pinned value is required", log)
		return
	}
	if cmd.Action == BrowserActionRecordAnswer && (cmd.AnswerID == "" || cmd.TabID == "" || cmd.ConversationID == "" || cmd.RequestID == "" || cmd.OperationID == "" || cmd.ObservedURL == "") {
		r.replyError(env, seam.CodeProtocolUnqualified, "browser answer reference fields are required", log)
		return
	}
	if (cmd.Action == BrowserActionCloseAnswer || cmd.Action == BrowserActionSaveAnswerPalace || cmd.Action == BrowserActionAnswerPalaceState || cmd.Action == BrowserActionPrepareAnswerPrime || cmd.Action == BrowserActionAnswerPrimeState) && cmd.AnswerID == "" {
		r.replyError(env, seam.CodeProtocolUnqualified, "browser answer id is required", log)
		return
	}
	if deps.BrowserControl == nil {
		r.replyError(env, seam.CodeRouteUnavailable, "browser control not wired", log)
		return
	}
	if deps.Endpoint != nil {
		cmd.Endpoint = *deps.Endpoint
	}
	lane := seam.LaneCommand
	if cmd.Action == BrowserActionState || cmd.Action == BrowserActionRetryHistory || cmd.Action == BrowserActionAnswerPalaceState || cmd.Action == BrowserActionPrepareAnswerPrime || cmd.Action == BrowserActionAnswerPrimeState {
		lane = seam.LaneDiagnostic
	}
	// An answer to a page dialog (Leave this page? among them) releases work that
	// waits on it, so it never queues behind a command on the command lane.
	if cmd.Action == BrowserActionStop || cmd.Action == "take_wheel" || cmd.Action == "stop_agent" || jsDialogAction(cmd.Action) || cmd.Action == BrowserActionPagePermissionDismiss {
		lane = seam.LaneCancel
	}
	ok, rej := deps.Lanes.SubmitRequest(lane, env, func(ctx context.Context) {
		result, err := deps.BrowserControl(ctx, cmd)
		if err != nil {
			log.Error("bridge: browser.control failed", "action", cmd.Action, "error_type", fmt.Sprintf("%T", err), "error", err.Error())
			r.replyError(env, seam.CodeRouteUnavailable, err.Error(), log)
			return
		}
		kind, out := OutboundWire(KindReply, SchemaBrowserControl, env.CorrelationID, result)
		log.Info("bridge: reply", "schema", SchemaBrowserControl, "action", cmd.Action, "outcome", result.Outcome)
		r.post(kind, out, env.CorrelationID)
	})
	if !ok {
		r.replyRejection(env, rej, log)
	}
}
