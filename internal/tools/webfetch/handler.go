package webfetch

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/google/uuid"

	"github.com/jeffpierce/gormlin/internal/browser/readsnap"
	"github.com/jeffpierce/gormlin/internal/egress"
	"github.com/jeffpierce/gormlin/internal/seam"
	"github.com/jeffpierce/gormlin/internal/tools"
)

const module = "web_fetch"

type errorReply struct {
	Code      string `json:"code"`
	Message   string `json:"message"`
	CauseType string `json:"cause_type,omitempty"`
	refusalDetail
}

// codeEgressRefused is a policy decision (typed refusal); codeEgressCheck is a
// check that could not run (a fault, left untyped).
const (
	codeEgressRefused = "ERR-WEB-FETCH-EGRESS"
	codeEgressCheck   = "ERR-WEB-FETCH-EGRESS-CHECK"
)

// Handler serves fetch_page calls through opener, sharing one process-wide
// admission gate and one snapshot store across every agent.
func Handler(opener Opener, check Egress) tools.RichHandler {
	return handler(opener, sharedGate, check, sharedSnapshots())
}

// Egress refuses a destination the calling agent's network policy forbids;
// the error it returns is the refusal's cause. nil means no policy is applied.
type Egress func(ctx context.Context, agent, rawURL string) error

// handler: a call with a cursor is served from its snapshot (servePage: no
// gate slot, no browser); every call without one is a fresh fetch.
func handler(opener Opener, g *gate, check Egress, store *readsnap.Store) tools.RichHandler {
	return func(ctx context.Context, call tools.ToolCall) (tools.ToolResult, error) {
		began := time.Now()
		req, f := parseRequest(call.Arguments)
		if f != nil {
			return refuse(ctx, "", "", f, began)
		}
		if req.Cursor != "" {
			return servePage(ctx, store, req, began)
		}
		return fetchFresh(ctx, call, opener, g, check, store, req, began)
	}
}

// fetchFresh loads the page, extracts its whole text once, closes the page
// and stores the text as a snapshot; the reply is its first (or last) page.
func fetchFresh(ctx context.Context, call tools.ToolCall, opener Opener, g *gate, check Egress, store *readsnap.Store, req request, began time.Time) (tools.ToolResult, error) {
	fetchID := uuid.NewString()
	t := req.target
	// No time limit: the call waits for its slot and the page until it is
	// read or the person or parent agent stops it.
	agent := callerAgent(ctx)
	if f := checkEgress(ctx, check, agent, t.URL); f != nil {
		return refuse(ctx, fetchID, t.Host, f, began)
	}
	release, waited, depth, err := g.acquire(ctx)
	if err != nil {
		f := timeoutFailure(ctx, "waiting for a fetch slot")
		if errors.Is(err, errQueueFull) {
			f = &failure{code: "ERR-WEB-FETCH-QUEUE-FULL", message: fmt.Sprintf("%d fetches are already waiting to start (limit %d, one start per second); try again shortly", depth, maxQueued)}
		}
		slog.InfoContext(ctx, "web_fetch queue refused", "module", module, "fetch_id", fetchID, "host", t.Host,
			"queue_depth", depth, "queue_limit", maxQueued, "code", f.code)
		return refuse(ctx, fetchID, t.Host, f, began)
	}
	defer release()
	slog.InfoContext(ctx, "web_fetch started", "module", module, "fetch_id", fetchID, "host", t.Host,
		"queued_ms", waited.Milliseconds(), "queue_depth_at_join", depth, "tool_call_id", call.ID,
		"selector_present", req.Selector != "", "from_end", req.FromEnd, "limit", req.Limit, "language", languageForLog(req.Language))
	session, err := opener.Open(ctx, t.URL, req.Language)
	if err != nil {
		return refuse(ctx, fetchID, t.Host, &failure{code: "ERR-WEB-FETCH-BROWSER", message: "the fetch browser was not ready; creation or cleanup may still be settling: " + err.Error()}, began)
	}
	out, f := run(ctx, session, req.Selector, fetchID, t.URL)
	closeCtx, closeCancel := context.WithTimeout(context.WithoutCancel(ctx), closeTimeout)
	closeErr := session.Close(closeCtx)
	closeCancel()
	if closeErr != nil {
		slog.WarnContext(ctx, "web_fetch browser close not confirmed", "module", module, "effect", "the fetch browser session may still be open", "fetch_id", fetchID, "cause", closeErr)
	}
	if final := out.finalURL(); f == nil && final != "" && final != t.URL {
		// The browser follows redirects itself; a destination it ended on is checked after the fact and withheld.
		f = checkEgress(ctx, check, agent, final)
	}
	if f != nil {
		return refuse(ctx, fetchID, t.Host, f, began)
	}
	return succeed(ctx, store, fetchID, t.Host, agent, req, out, began)
}

func refuse(ctx context.Context, fetchID, host string, f *failure, began time.Time) (tools.ToolResult, error) {
	slog.InfoContext(ctx, "web_fetch finished", "module", module, "fetch_id", fetchID, "host", host,
		"outcome", "refused", "code", f.code, "reason", f.detail.Reason, "cause", f.message, "duration_ms", time.Since(began).Milliseconds())
	reply := errorReply{Code: f.code, Message: f.message, refusalDetail: f.detail}
	if f.code == codeEgressRefused {
		reply.CauseType = string(seam.RefusalPolicyHold)
	}
	result, err := tools.JSONResult(reply)
	result.IsError = true
	return result, err
}

// callerAgent is the agent id egress rows are keyed by.
func callerAgent(ctx context.Context) string {
	if id := tools.ExecutionContextFrom(ctx).StandingAgentID; id != "" {
		return string(id)
	}
	return tools.OriginFromContext(ctx).ID
}

func checkEgress(ctx context.Context, check Egress, agent, rawURL string) *failure {
	if check == nil {
		return nil
	}
	if err := check(ctx, agent, rawURL); err != nil {
		var denied *egress.Denied
		if errors.As(err, &denied) {
			return &failure{code: codeEgressRefused, message: err.Error()}
		}
		return &failure{code: codeEgressCheck, message: err.Error()}
	}
	return nil
}
