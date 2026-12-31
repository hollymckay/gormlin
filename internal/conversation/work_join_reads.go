package conversation

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/jeffpierce/gormlin/internal/seam"
)

// Narrow exported reads of the in-process work registry, child state and
// dispatch journal for the DAG and review owners. Each answers one question
// for those owners.

// WorkChildResultIDs returns the ids of the child results a producer's work
// origin has captured, ascending by result sequence.
func (s *Store) WorkChildResultIDs(producer seam.WorkProducerIdentity, origin seam.OpaqueID) ([]seam.OpaqueID, error) {
	rows, err := s.childResultsOf(origin)
	if err != nil {
		return nil, err
	}
	out := make([]seam.OpaqueID, 0, len(rows))
	for _, obs := range rows {
		if obs.Producer == producer {
			out = append(out, obs.ResultID)
		}
	}
	return out, nil
}

// WorkOriginHasInvocation reports whether a work origin accepted an invocation.
func (s *Store) WorkOriginHasInvocation(origin seam.OpaqueID) bool {
	work.mu.Lock()
	defer work.mu.Unlock()
	return len(work.invocations[origin]) > 0
}

// WorkInvocationOperations lists the operation ids of an origin's invocation
// chain: the first invocation, then continuations in sequence order.
func (s *Store) WorkInvocationOperations(origin seam.OpaqueID) []seam.OpaqueID {
	work.mu.Lock()
	defer work.mu.Unlock()
	return invocationOperationsLocked(origin)
}

// WorkLatestPlanCommand returns the command id of an origin's newest plan.
func (s *Store) WorkLatestPlanCommand(origin seam.OpaqueID) (string, bool) {
	work.mu.Lock()
	defer work.mu.Unlock()
	plans := work.plans[origin]
	if len(plans) == 0 {
		return "", false
	}
	return string(plans[len(plans)-1].CommandID), true
}

// WorkOriginSelection returns the binding or route-model selection a work
// origin was accepted with.
func (s *Store) WorkOriginSelection(origin seam.OpaqueID) (seam.WorkBindingIntent, *seam.RouteModelCoordinate, error) {
	entry, err := s.workOriginForRead(origin)
	if err != nil {
		return seam.WorkBindingIntent{}, nil, err
	}
	return entry.binding, seam.CloneRouteModelCoordinate(entry.routeModel), nil
}

// AcceptedDispatchEvidence returns an operation's accepted envelope, the work
// or surface origin it was accepted for, and its endpoint.
func (s *Store) AcceptedDispatchEvidence(_ context.Context, op seam.OpaqueID) (seam.Accepted, *seam.AcceptedOrigin, seam.SurfaceEndpoint, error) {
	intent, ok := dispatchIntentFor(string(op))
	if !ok {
		return seam.Accepted{}, nil, seam.SurfaceEndpoint{}, conversationMissing("dispatch_missing")
	}
	var accepted seam.Accepted
	if err := json.Unmarshal([]byte(intent.AcceptedJSON), &accepted); err != nil {
		return seam.Accepted{}, nil, seam.SurfaceEndpoint{}, fmt.Errorf("conversation: accepted record of %s is unreadable: %w", op, err)
	}
	var origin struct {
		Origin   *seam.AcceptedOrigin `json:"origin"`
		Endpoint seam.SurfaceEndpoint `json:"endpoint"`
	}
	if err := json.Unmarshal([]byte(intent.OriginJSON), &origin); err != nil {
		return seam.Accepted{}, nil, seam.SurfaceEndpoint{}, fmt.Errorf("conversation: accepted origin of %s is unreadable: %w", op, err)
	}
	return accepted, origin.Origin, origin.Endpoint, nil
}

// OtherActiveDispatch reports whether a conversation has an active dispatch
// other than op.
func (s *Store) OtherActiveDispatch(conversation, op seam.OpaqueID) bool {
	for _, in := range activeIntentsFor(string(conversation)) {
		if in.OperationID != string(op) {
			return true
		}
	}
	return false
}

// OperationHasResult reports whether an operation retains its result frame.
func (s *Store) OperationHasResult(op seam.OpaqueID) bool {
	_, ok := operationFrame(op, "result")
	return ok
}

// OperationToolStarted reports whether an operation retains a tool.started
// stream frame for the tool call id.
func (s *Store) OperationToolStarted(op seam.OpaqueID, toolCallID string) bool {
	intent, ok := dispatchIntentFor(string(op))
	if !ok {
		return false
	}
	for _, frame := range journalFramesAfter(intent.ConversationID, 0) {
		if frame.OperationID != op || frame.SchemaVersion != seam.SchemaStreamEvent {
			continue
		}
		var event seam.StreamEvent
		if json.Unmarshal(frame.Payload, &event) != nil || event.EventType != seam.StreamToolStarted || event.Delta == nil {
			continue
		}
		for _, block := range event.Delta.Blocks {
			if block.ToolCall != nil && string(block.ToolCall.ID) == toolCallID {
				return true
			}
		}
	}
	return false
}

// ConversationCoordinateCurrent reports whether a conversation still has
// exactly this head, generation and standing agent.
func (s *Store) ConversationCoordinateCurrent(ctx context.Context, want seam.ConversationCoordinate) (bool, error) {
	got, err := readCoordinate(ctx, want.ConversationID)
	var typed seam.TypedError
	if errors.As(err, &typed) && typed.Code == seam.CodeConversationMissing {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return got == want, nil
}
