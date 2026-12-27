package conversation

import (
	"context"
	"encoding/json"
	"log/slog"
	"slices"

	"github.com/jeffpierce/gormlin/internal/seam"
)

// Work-domain join: the readers child capture, policy resume and message
// producers need, answered from the work registry (work_state.go), the child
// state (child_state.go) and the dispatch journal (journal_book.go).

// registerWorkOrigin is the one entry point that makes an accepted child or
// wake origin known to the work executor (work.origins) and to live control
// (RecordWorkOrigin). Child admission, the boot load of child assignments and
// wake admission call it.
func registerWorkOrigin(id seam.OpaqueID, identity seam.WorkProducerIdentity, revision int64, origin dispatchOrigin) {
	work.mu.Lock()
	work.origins[id] = workOriginEntry{revision: revision, origin: origin, producer: identity}
	work.mu.Unlock()
	RecordWorkOrigin(id, identity.Kind, origin.kind, string(origin.operationID), identity)
	slog.Debug("work origin registered", "module", "conversation", "work_origin_id", id, "origin_kind", origin.kind,
		"producer_kind", identity.Kind, "operation_id", origin.operationID)
}

// registerChildWorkOrigin registers an admitted child from its assignment.
func registerChildWorkOrigin(rec childOriginRecord) {
	adm := rec.Admission
	registerWorkOrigin(adm.WorkOriginID, adm.Producer, adm.ProducerRevision, dispatchOrigin{kind: "child",
		operationID: adm.OperationID, target: adm.Child, binding: adm.Binding, routeModel: adm.RouteModel, input: rec.Command.Input,
		traceID: adm.TraceID, parentUnitID: adm.ParentUnitID, operatorGrant: adm.OperatorGrant.Clone()})
}

// joinChildOutcomeCandidates returns the retained outcome sources of a child
// origin: admission decisions, then in the order the turns ran the provider
// results of its invocations and the conversation results that follow one in
// the same conversation, then an operator stop that is its own result. A Jobs
// attempt has one result, so other turns in its worker's chat are left out.
func joinChildOutcomeCandidates(_ context.Context, origin seam.OpaqueID) ([]seam.ChildOutcomeSource, error) {
	var out []seam.ChildOutcomeSource
	add := func(kind string, op, receipt, decision seam.OpaqueID) {
		if receipt == "" {
			return
		}
		out = append(out, seam.ChildOutcomeSource{Key: kind + ":" + string(receipt), Source: seam.ChildResultSource{Kind: kind, OperationID: op, ReceiptID: receipt, DecisionCommandID: decision}})
	}
	work.mu.Lock()
	for k, d := range work.decisions {
		if k.origin == origin {
			add(childSourceAdmission, d.Observation.OperationID, d.ReceiptID, d.Command.CommandID)
		}
	}
	stop, stopped := work.stops[origin]
	ops := invocationOperationsLocked(origin)
	registered := registeredOperationsLocked()
	jobsWorker := work.origins[origin].producer.Kind == seam.DAGRunWorkProducerKind
	work.mu.Unlock()
	for _, op := range ops {
		if receipt, ok := resultReceipt(op); ok {
			add(childSourceProvider, op, receipt, "")
		} else if source, ok := localAbandonmentSource(op); ok {
			add(source.Kind, source.OperationID, source.ReceiptID, "")
		}
		if jobsWorker {
			continue
		}
		for _, later := range laterAccepted(op) {
			if slices.Contains(ops, later) {
				break // the turns after it are read with it
			}
			if registered[later] {
				continue
			}
			if receipt, ok := resultReceipt(later); ok {
				add(childSourceConversation, later, receipt, "")
			}
		}
	}
	if stopped && operatorStopOwnsResult(stop) {
		add(childSourceOperatorStop, stop.receipt.LatestOperationID, stop.receipt.StopID, "")
	}
	slog.Debug("child outcome candidates", "module", "conversation", "work_origin_id", origin, "candidates", len(out))
	return out, nil
}

// joinWorkInvocationRegistered reports whether an operation is a registered
// work invocation (first or continuation) of any origin.
func joinWorkInvocationRegistered(_ context.Context, operation seam.OpaqueID) (bool, error) {
	work.mu.Lock()
	defer work.mu.Unlock()
	return registeredOperationsLocked()[operation], nil
}

// joinConversationResultAnchor finds the newest accepted invocation of this
// origin whose accepted frame precedes the later accepted operation's frame in
// the same conversation, with both conversation sequences.
func joinConversationResultAnchor(_ context.Context, origin seam.OpaqueID, later seam.Accepted) (anchor seam.OpaqueID, anchorSequence, laterSequence int64, found bool, err error) {
	laterFrame, ok := operationFrame(later.OperationID, "accepted")
	if !ok || laterFrame.ConversationID != later.ConversationID {
		slog.Debug("conversation result anchor: later accepted frame not retained", "module", "conversation", "work_origin_id", origin, "operation_id", later.OperationID)
		return "", 0, 0, false, nil
	}
	laterSequence = laterFrame.ConversationSequence
	work.mu.Lock()
	ops := invocationOperationsLocked(origin)
	work.mu.Unlock()
	for _, op := range ops {
		frame, ok := operationFrame(op, "accepted")
		if !ok || frame.ConversationID != later.ConversationID || frame.ConversationSequence >= laterSequence {
			continue
		}
		if !found || frame.ConversationSequence > anchorSequence {
			anchor, anchorSequence, found = op, frame.ConversationSequence, true
		}
	}
	slog.Debug("conversation result anchor", "module", "conversation", "work_origin_id", origin, "operation_id", later.OperationID,
		"anchor_operation_id", anchor, "anchor_sequence", anchorSequence, "later_sequence", laterSequence, "found", found)
	return anchor, anchorSequence, laterSequence, found, nil
}

// registeredOperationsLocked is every operation id that is a work invocation.
// The caller holds work.mu.
func registeredOperationsLocked() map[seam.OpaqueID]bool {
	out := map[seam.OpaqueID]bool{}
	for _, list := range work.invocations {
		for _, inv := range list {
			out[seam.OpaqueID(inv.OperationID)] = true
		}
	}
	return out
}

// invocationOperationsLocked lists an origin's invocation operations in
// sequence order. The caller holds work.mu.
func invocationOperationsLocked(origin seam.OpaqueID) []seam.OpaqueID {
	var out []seam.OpaqueID
	for _, inv := range work.invocations[origin] {
		out = append(out, seam.OpaqueID(inv.OperationID))
	}
	return out
}

// operationFrame returns an accepted operation's frame with this event key
// from the dispatch journal, where AppendFrame keeps accepted, stream and
// result frames.
func operationFrame(op seam.OpaqueID, event string) (seam.ConversationFrame, bool) {
	return journalFrameFor(op, event)
}

// resultReceipt returns the receipt id named by an operation's result frame.
func resultReceipt(op seam.OpaqueID) (seam.OpaqueID, bool) {
	frame, ok := operationFrame(op, "result")
	if !ok || frame.SchemaVersion != seam.SchemaResult {
		return "", false
	}
	var result struct {
		ReceiptID seam.OpaqueID `json:"receipt_id"`
	}
	if json.Unmarshal(frame.Payload, &result) != nil || result.ReceiptID == "" {
		return "", false
	}
	return result.ReceiptID, true
}

// laterAccepted lists operations accepted after op in op's conversation.
func laterAccepted(op seam.OpaqueID) []seam.OpaqueID {
	first, ok := operationFrame(op, "accepted")
	if !ok {
		return nil
	}
	var out []seam.OpaqueID
	for _, frame := range journalFramesAfter(string(first.ConversationID), first.ConversationSequence) {
		if frame.EventKey == "accepted" && frame.OperationID != op {
			out = append(out, frame.OperationID)
		}
	}
	return out
}
