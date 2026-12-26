package mcpclient

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/google/uuid"
	"github.com/jeffpierce/gormlin/internal/diag"
	"github.com/jeffpierce/gormlin/internal/seam"
	"github.com/jeffpierce/gormlin/internal/tools"
)

// Call runs one MCP tool call. It is one unit of work: its one canonical
// event (unit_kind mcp.call) is written when Call returns, after the server's
// answer was read or the call's failure was seen, with the typed cause.
func (m *Manager) Call(ctx context.Context, name, tool string, arguments json.RawMessage) (result seam.MCPCallResult, err error) {
	if ctx == nil {
		ctx = context.Background()
	}
	execution := tools.ExecutionContextFrom(ctx)
	ctx, unit := diag.StartUnit(ctx, m.log, diag.UnitSpec{Kind: "mcp.call", Module: seam.ModuleMCPClient, OperationID: execution.OperationID})
	defer unit.End(&err)
	unit.Set("server", name)
	unit.Set("tool", tool)
	unit.Set("tool_call_id", execution.ToolCallID)
	unit.Set("call_config_revision", execution.ConfigRevision.String())
	var end callEnd
	result, end, err = m.call(ctx, unit, name, tool, arguments)
	end.record(unit)
	if err != nil {
		err = &CallFailure{err: err, cause: end.cause, effect: end.effect}
	}
	return result, err
}

func (m *Manager) call(ctx context.Context, unit *diag.Unit, name, tool string, arguments json.RawMessage) (seam.MCPCallResult, callEnd, error) {
	if len(arguments) == 0 {
		arguments = json.RawMessage(`{}`)
	}
	var object map[string]json.RawMessage
	if err := json.Unmarshal(arguments, &object); err != nil || object == nil {
		return seam.MCPCallResult{}, refusedCall("invalid_arguments", seam.PhaseValidation), errors.New("MCP tool arguments must be a JSON object")
	}
	s, err := m.acquireForCall(ctx, name)
	if err != nil {
		var open *laneOpenFailure
		if errors.As(err, &open) {
			// Nothing was sent, and the conversation's next call tries to
			// open its session again. The connection's own cause is kept.
			end := refusedCall("conversation_session_failed", seam.PhaseRouting)
			end.cause.Retryability = seam.RetrySafeAfterBackoff
			unit.Set("session_cause", open.cause)
			if open.stderr != "" {
				unit.Set("stderr_tail", open.stderr)
			}
			return seam.MCPCallResult{}, end, err
		}
		return seam.MCPCallResult{}, refusedCall("server_unavailable", seam.PhaseRouting), err
	}
	defer s.release()
	if s.conversation != "" {
		unit.Set("session_scope", "conversation")
	} else {
		unit.Set("session_scope", "server")
	}
	unit.Set("generation", s.generation)
	unit.Set("connection_config_revision", s.configRevision)
	unit.Set("protocol_version", s.protocolVersion)
	if s.hidden[tool] {
		return seam.MCPCallResult{}, refusedCall("tool_hidden", seam.PhaseValidation), errHiddenTool
	}
	if tool == "" {
		return seam.MCPCallResult{}, refusedCall("tool_name_missing", seam.PhaseValidation), errors.New("MCP tool name is required")
	}
	// Freeze exactly the bytes the reviewed adapter inspected, before asking.
	arguments = append(json.RawMessage(nil), arguments...)
	reviewed, err := m.prepareReviewedSend(ctx, s, name, tool, arguments)
	if err != nil {
		return seam.MCPCallResult{}, refusedCall("reviewed_send_unresolved", seam.PhaseValidation), err
	}
	if reviewed != nil {
		if err := reviewed.approve(ctx); err != nil {
			return seam.MCPCallResult{}, refusedCall("exact_send_not_approved", seam.PhaseValidation), err
		}
	}
	callCtx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	// The session's end stops the call too, marked as such: when the SDK fails
	// the connection the session ends at once, and the call's own wire, not
	// the stop that followed, says why it failed (classifyWire).
	stop := context.AfterFunc(s.ctx, func() { cancel(errSessionEnded) })
	defer stop()
	// The SDK request is cancelled only after a stopped call has handed the
	// server the person's cancel for any question it was still asking.
	// It carries the call's cause, so a round can tell the session's end
	// (errSessionEnded) from the person's stop (authenticationError).
	sendCtx, cancelSend := context.WithCancelCause(context.WithoutCancel(callCtx))
	defer cancelSend(nil)
	unit.Set("call_id", uuid.NewString())
	execution := tools.ExecutionContextFrom(ctx)
	// The call is tracked before it is sent: a request the server makes of
	// Gormlin while serving it belongs to this call's conversation.
	tracked := s.requests.calls.begin(callCtx, execution)
	defer s.requests.calls.end(tracked)
	stopSend := context.AfterFunc(callCtx, func() { s.requests.settle(tracked); cancelSend(context.Cause(callCtx)) })
	defer stopSend()
	s.requests.announceForCall(tracked)
	stopStage := unit.Stage("send")
	var outcome roundsOutcome
	if reviewed == nil {
		outcome = s.callWithInputRounds(callCtx, sendCtx, tracked, tool, arguments)
	} else {
		if err := reviewed.check(callCtx); err != nil {
			stopStage()
			return seam.MCPCallResult{}, refusedCall("reviewed_send_changed", seam.PhaseValidation), err
		}
		if err := tools.CheckExecutionOperatorGrant(callCtx); err != nil {
			stopStage()
			return seam.MCPCallResult{}, refusedCall("operator_grant_revoked", seam.PhaseValidation), err
		}
		// This route cannot continue an input round, so cancellation can
		// stop the SDK request immediately rather than via the detached context.
		outcome = s.sendApprovedOnce(callCtx, tracked, tool, reviewed.args)
	}
	stopStage()
	unit.Count("input_rounds", int64(outcome.rounds))
	result, end, err := m.settleCall(callCtx, s, tracked, name, tool, outcome)
	if reviewed != nil {
		if err != nil && end.effect != seam.EffectNone {
			end.cause.Retryability = seam.RetryNever
		}
		m.rememberReviewedSend(reviewed, end, err)
	}
	if err != nil && outcome.answered > 0 {
		// The server answered an earlier round of this call, so whatever ended
		// a later one cannot show that nothing ran.
		end = end.afterDelivery()
		unit.Set("earlier_rounds_answered", int64(outcome.answered))
	}
	return result, end, err
}

// settleCall turns what the rounds returned into the call's result and end.
func (m *Manager) settleCall(callCtx context.Context, s *runtimeSession, tracked *trackedCall, name, tool string, outcome roundsOutcome) (seam.MCPCallResult, callEnd, error) {
	sessionID := s.client.ID()
	if outcome.err == nil && callCtx.Err() != nil && !errors.Is(context.Cause(callCtx), errSessionEnded) {
		// A stopped call's result is not used, even when the server finished
		// after reading the person's cancel. A session that ended under the
		// call did not stop it: the round's own end says what happened.
		outcome.err, outcome.cause = errors.New("MCP call stopped"), "stopped"
	}
	authRequired := isAuthenticationError(outcome.typedErr)
	if authRequired {
		m.markAuthenticationRequired(name, s)
	}
	if outcome.err != nil {
		return seam.MCPCallResult{}, roundsFailure(callCtx, outcome, sessionID), outcome.err
	}
	if !outcome.captured {
		if refusal := tracked.refused(); refusal != "" && outcome.typedErr != nil {
			end := classifyCallFailure(callCtx, outcome.wire, outcome.typedErr, sessionID)
			end.outcome, end.actionable, end.cause.Type = seam.UnitOutcomeRefused, false, "server_request_refused"
			return seam.MCPCallResult{}, end, errors.New(refusal)
		}
		if outcome.typedErr != nil {
			end := classifyCallFailure(callCtx, outcome.wire, outcome.typedErr, sessionID)
			if authRequired {
				return seam.MCPCallResult{}, end, errors.New(authRequiredMessage)
			}
			text := end.failureText(name) // before end is returned: it notes its decision there
			return seam.MCPCallResult{}, end, errors.New(text)
		}
		end := callEnd{outcome: seam.UnitOutcomeFailed, effect: seam.EffectUnknown, actionable: true,
			cause: seam.Cause{Source: "mcp_client", Type: "uncorrelated_response", Phase: seam.PhaseReconciliation, Retryability: seam.RetryNever}}
		return seam.MCPCallResult{}, end, errors.New("MCP call response was not correlated")
	}
	raw := outcome.raw
	if err := validateCompleteResult(raw); err != nil {
		end := callEnd{outcome: seam.UnitOutcomeFailed, effect: seam.EffectUnknown, actionable: true,
			cause: seam.Cause{Source: "mcp_server", Type: "incomplete_result", Phase: seam.PhaseProvider, Retryability: seam.RetryNever, Detail: err.Error()}}
		return seam.MCPCallResult{}, end, err
	}
	end := callEnd{outcome: seam.UnitOutcomeCompleted, effect: seam.EffectCommitted}
	var remote struct {
		IsError bool `json:"isError"`
	}
	_ = json.Unmarshal(raw, &remote)
	end.remoteIsError = remote.IsError
	// The SDK could not type the result, but the raw result was read.
	end.rawRecovered = !remote.IsError && outcome.typedErr != nil
	return seam.MCPCallResult{Server: name, Tool: tool, Generation: s.generation, Result: raw, Notes: tracked.takeNotes()}, end, nil
}

// roundsFailure is the end of a call Gormlin's own rounds ended: stopped,
// a bound reached, an input request it could not answer.
func roundsFailure(callCtx context.Context, outcome roundsOutcome, sessionID string) callEnd {
	ids := outcome.wire.scrubIDs(sessionID)
	// Only the call's own final result shows it took effect. An input_required
	// reply is a question, not a commitment, and a cancel round's answer is
	// discarded: either way the effect is unknown.
	effect := seam.EffectUnknown
	if outcome.final {
		effect = seam.EffectCommitted // the server finished; Gormlin set the answer aside
	}
	end := callEnd{outcome: seam.UnitOutcomeFailed, effect: effect, actionable: true,
		cause: seam.Cause{Source: "mcp_client", Type: outcome.cause, Phase: seam.PhaseProvider, Retryability: seam.RetryNever,
			Detail: scrubSessionIDs(outcome.err.Error(), ids)}}
	switch {
	case callCtx.Err() != nil && errors.Is(context.Cause(callCtx), context.DeadlineExceeded):
		// The caller's deadline, not a person: the server took too long.
		end.outcome, end.cause.Type, end.cause.Phase, end.cause.Retryability = seam.UnitOutcomeTimeout, "timed_out", seam.PhaseTransport, seam.RetryCauseDependent
	case outcome.cause == "stopped" || outcome.cause == "stopped_during_input" || callCtx.Err() != nil:
		end.outcome, end.actionable = seam.UnitOutcomeCancelled, false
		end.cause.Code, end.cause.Phase, end.cause.Retryability = seam.CodeCancelled, seam.PhaseCancellation, seam.RetryAfterUserAction
	case outcome.cause == "input_request_unanswerable":
		end.outcome, end.actionable = seam.UnitOutcomeRefused, false
	}
	if outcome.typedErr != nil && end.outcome == seam.UnitOutcomeFailed {
		end.cause.Chain = unwrapChain(outcome.typedErr)
		for i, link := range end.cause.Chain {
			end.cause.Chain[i] = scrubSessionIDs(link, ids)
		}
	}
	return end
}

// refusedCall is a call Gormlin refused before anything was sent.
func refusedCall(kind string, phase seam.Phase) callEnd {
	return callEnd{outcome: seam.UnitOutcomeRefused, effect: seam.EffectNone,
		cause: seam.Cause{Source: "gormlin", Type: kind, Phase: phase, Retryability: seam.RetryNever}}
}

// validateCompleteResult checks the final result of a call. A result asking
// for input never reaches it: callWithInputRounds answers those and resends.
func validateCompleteResult(raw json.RawMessage) error {
	var result struct {
		Content    json.RawMessage `json:"content"`
		Structured json.RawMessage `json:"structuredContent"`
	}
	if err := json.Unmarshal(raw, &result); err != nil {
		return errors.New("MCP call returned a malformed result")
	}
	if len(result.Content) == 0 || string(result.Content) == "null" {
		if len(result.Structured) == 0 || string(result.Structured) == "null" {
			return errors.New("MCP call returned an incomplete result")
		}
	}
	return nil
}
