package bridge

// route_windowcontrol.go -- the gormlin.window.control.v1
// page->host command that lets the product's titlebar drive the native
// window (minimize/maximize/restore/close). Follows route_stagerect.go's
// shape: a small decoded payload, a handler callback closed over in Deps so
// this package stays free of an internal/shell import, and causal logging
// at each step of the command's life.

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"

	"github.com/jeffpierce/gormlin/internal/hostwire"
	"github.com/jeffpierce/gormlin/internal/seam"
)

// The window control wire types live in internal/hostwire, where tools/wiregen
// generates the page types from them.
type (
	WindowControlAction = hostwire.WindowControlAction
	WindowObservedState = hostwire.WindowObservedState
	WindowControlEvent  = hostwire.WindowControlEvent
	WindowControlReply  = hostwire.WindowControlReply
)

const (
	WindowActionReadState = hostwire.WindowActionReadState
	WindowActionMinimize  = hostwire.WindowActionMinimize
	WindowActionMaximize  = hostwire.WindowActionMaximize
	WindowActionRestore   = hostwire.WindowActionRestore
	WindowActionClose     = hostwire.WindowActionClose
	WindowActionBeginMove = hostwire.WindowActionBeginMove
)

// windowControlActions is the admitted action vocabulary for decode-time
// validation, kept as a set literal beside the constants above so adding a verb
// touches exactly one place. internal/bridge/route_startup.go's held gate
// validates against this same map, so the drag is available during a startup
// hold too, as required since native window
// controls are in the held allowlist.
var windowControlActions = map[WindowControlAction]struct{}{
	WindowActionReadState: {},
	WindowActionMinimize:  {},
	WindowActionMaximize:  {},
	WindowActionRestore:   {},
	WindowActionClose:     {},
	WindowActionBeginMove: {},
}

// routeWindowControl handles one gormlin.window.control.v1 command. Admitted
// to the command lane like routeSend/routeCancel: it is a discrete,
// user-initiated action with a definite one-shot outcome the page waits on
// to update the titlebar's button state, unlike stage.rect's fire-and-forget
// per-frame geometry reports.
func (r *Router) routeWindowControl(env Envelope, deps Deps, log *slog.Logger) {
	var cmd WindowControlEvent
	if err := json.Unmarshal(env.Payload, &cmd); err != nil {
		log.Warn("bridge: window.control payload decode failed", "error_type", "payload_decode", "error", err.Error())
		r.replyError(env, seam.CodeProtocolUnqualified, "malformed window.control payload: "+err.Error(), log)
		return
	}
	if _, known := windowControlActions[cmd.Action]; !known {
		r.replyError(env, seam.CodeProtocolUnqualified, "unknown window control action: "+string(cmd.Action), log)
		return
	}
	log.Info("bridge: window.control received", "action", cmd.Action)

	if deps.WindowControl == nil {
		log.Warn("bridge: window.control dropped; no handler wired")
		r.replyError(env, seam.CodeRouteUnavailable, "window control not wired", log)
		return
	}

	log.Info("bridge: route", "lane", seam.LaneCommand)
	ok, rej := deps.Lanes.SubmitRequest(seam.LaneCommand, env, func(ctx context.Context) {
		log.Info("bridge: window.control attempted", "action", cmd.Action)
		observed, err := deps.WindowControl(string(cmd.Action))
		// Report what Windows returned, not what was asked: this log fires
		// whether or not the action succeeded, since dispatchWindowState
		// (internal/shell) always reads the HWND back after acting.
		log.Info("bridge: window.control observed", "action", cmd.Action, "observed_state", observed)
		if err != nil {
			log.Error("bridge: window.control failed", "action", cmd.Action, "observed_state", observed,
				"error_type", fmt.Sprintf("%T", err), "error", err.Error())
			r.replyError(env, seam.CodeRouteUnavailable, err.Error(), log)
			return
		}
		kind, out := OutboundWire(KindReply, SchemaWindowControl, env.CorrelationID, WindowControlReply{
			Action:        cmd.Action,
			ObservedState: WindowObservedState(observed),
		})
		log.Info("bridge: reply", "schema", SchemaWindowControl)
		r.post(kind, out, env.CorrelationID)
	})
	if !ok {
		r.replyRejection(env, rej, log)
	}
}
