package message

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"strings"

	"github.com/jeffpierce/gormlin/internal/contextbrief"
	"github.com/jeffpierce/gormlin/internal/provider"
	"github.com/jeffpierce/gormlin/internal/seam"
)

// One ordinary provider round, with its normal prefix and tool catalog. Only
// the controlled call can reach the tool loop. A rejected tool comes back
// through preparation too; neither case gets another handoff attempt.
type handoffPhase uint8

const (
	handoffIdle handoffPhase = iota
	handoffRequested
	handoffRejected
	handoffSubmitted
)

func (a *Authority) requestAutoHandoff(ctx context.Context, job *dispatchJob, req seam.DispatchRequest, window int64) bool {
	if job.handoff != handoffIdle || job.contextOverflow != nil || req.Binding.ExecutionMode != seam.ExecutionModeOrdinary ||
		a.requestContextRollover == nil || a.finishContextRollover == nil || a.toolRegistry == nil || job.cmd.Origin == nil ||
		(job.cmd.Origin.Kind != seam.WriterKindLocalGUI && job.cmd.Origin.Kind != seam.WriterKindWork) ||
		!admitted(job.hostDefinitions, "introspect") || !job.admitted.Allows("introspect", "compact_controlled") {
		return false
	}
	a.mu.Lock()
	slash := job.op.contextCompactionTrigger == "slash"
	a.mu.Unlock()
	if slash {
		return false
	}
	pending, ok := handoffInput(job)
	if !ok {
		return false
	}
	if set := job.toolLoad; set != nil && set.IsDeferred("introspect") && !set.IsLoaded("introspect") {
		if _, err := set.Search(json.RawMessage(`{"query":"select:introspect"}`)); err != nil {
			return false
		}
	}
	if delivered, _ := job.deliveredToolTokens(window); delivered == 0 {
		return false
	}
	a.mu.Lock()
	job.op.handoffInput, job.op.hostRequestedHandoff = pending, true
	a.mu.Unlock()
	job.handoff = handoffRequested
	a.openControlledCompactionCard(ctx, job, job.policyStream)
	return true
}

// HostRequestedHandoff reports that this operation's handoff was ordered by the host.
func (a *Authority) HostRequestedHandoff(operation seam.OpaqueID) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	op := a.inFlight[operation]
	return op != nil && op.hostRequestedHandoff
}

// Append only to this adapter view, after freezing the ordinary prefix. A
// failed handoff must not leave a live command in the resumed prompt.
func appendAutoHandoff(req *seam.DispatchRequest) {
	// Native Anthropic deferral requires a tool_reference unless eager.
	if req.HostTools != nil && req.HostTools.Deferral != nil {
		host := *req.HostTools
		d := *host.Deferral
		d.Deferred = maps.Clone(d.Deferred)
		delete(d.Deferred, "introspect")
		host.Deferral = &d
		req.HostTools = &host
	}
	var after uint64
	if w := req.WorkingTurns; w != nil && len(w.Turns) > 0 {
		after = w.Turns[len(w.Turns)-1].Sequence
	}
	req.HostPromptAppends = append(cloneHostPromptAppends(req.HostPromptAppends), seam.HostPromptAppend{AfterSequence: after, Text: "\n\n[GORMLIN HOST: automatic compaction] Before any further work call only introspect action compact_controlled once. No prose or other calls. Write session_summary and the handoff (" + contextbrief.HeadingNames() + "). The host carries the active input separately. Identify what remains unanswered; preserve current constraints, exact next action and full IDs of work in flight. Do not claim work or replies not yet delivered. Pass only action, session_summary and handoff, no profile or scope: the host knows where to save them. The host continues from the handoff."})
}

// Acknowledging an inbox batch during handoff does not answer it. Only
// limit the summary source; checkpoint projection uses the full journal.
func beforeHandoffBoundary(req seam.DispatchRequest, boundary uint64) seam.DispatchRequest {
	if boundary != 0 && req.WorkingTurns != nil {
		prefix := *req.WorkingTurns
		for i, turn := range prefix.Turns {
			if turn.Sequence >= boundary {
				prefix.Turns = prefix.Turns[:i:i]
				req.WorkingTurns = &prefix
				break
			}
		}
	}
	return req
}

type handoffSink struct{}

func (handoffSink) Emit(seam.StreamEvent) error { return nil }

func isHandoffCall(out seam.DispatchOutcome) bool {
	if out.StopReason != seam.StopReasonToolUse || len(out.ToolCalls) != 1 || out.ToolCalls[0].Name != "introspect" {
		return false
	}
	var args map[string]json.RawMessage
	var action string
	return json.Unmarshal(out.ToolCalls[0].Arguments, &args) == nil && json.Unmarshal(args["action"], &action) == nil && action == "compact_controlled"
}

// Keep accepted text out of Palace and attach it to the durable checkpoint,
// including when queued input rather than a synthetic wake resumes the chat.
// Attachments and larger inputs need the summary path's original blocks.
func handoffInput(job *dispatchJob) (string, bool) {
	var b strings.Builder
	add := func(content seam.Content) bool {
		for _, block := range content.Blocks {
			if block.Type != seam.ContentBlockText || len(block.Text) > seam.MaxHandoffInputBytes-b.Len() {
				return false
			}
			b.WriteString(block.Text)
		}
		return true
	}
	if !add(job.cmd.Input) {
		return "", false
	}
	if job.working != nil {
		for _, turn := range job.working.Turns {
			if turn.Sequence == 0 || len(turn.ControlLinks) == 0 {
				continue
			}
			if b.Len() >= seam.MaxHandoffInputBytes {
				return "", false
			}
			b.WriteByte('\n')
			if !add(turn.Content) {
				return "", false
			}
		}
	}
	return b.String(), true
}

func recoverHandoff(binding seam.BindingCoordinate, out seam.DispatchOutcome, err error) bool {
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) || (out.Started != nil && !*out.Started) {
		return false
	}
	if _, overflow := seam.ContextOverflowOf(out.Failure, err); overflow {
		return false
	}
	_, retry := provider.ClassifyHTTPRetry(binding, out, err, false)
	return !retry
}
