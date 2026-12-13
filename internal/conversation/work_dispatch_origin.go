package conversation

import (
	"context"
	"encoding/json"
	"log/slog"

	"github.com/jeffpierce/gormlin/internal/diag"
	"github.com/jeffpierce/gormlin/internal/seam"
)

type dispatchOrigin struct {
	kind          string
	operationID   seam.OpaqueID
	target        seam.ConversationCoordinate
	binding       seam.WorkBindingIntent
	routeModel    *seam.RouteModelCoordinate
	operatorGrant *seam.OperatorGrantSnapshot
	input         seam.Content
	// traceID and parentUnitID are the durable diagnostic parent of a child
	// origin: the trace and unit that admitted it. Empty for other kinds.
	traceID      seam.OpaqueID
	parentUnitID string
}

// spawnTraceParent is the durable diagnostic parent of work admitted now:
// the trace and unit id of the unit in ctx (the spawning tool call or turn),
// or a fresh trace and no parent when ctx carries none.
func spawnTraceParent(ctx context.Context) (seam.OpaqueID, string) {
	if u := diag.UnitFrom(ctx); u != nil {
		return seam.OpaqueID(u.TraceID()), u.UnitID()
	}
	return seam.NewOpaqueID(), ""
}

// WorkTraceParent reports the durable diagnostic parent of this dispatch's
// origin, so its turn joins the trace of the unit that admitted the work even
// though the work executor sends it later on its own context. ok is false
// when the origin is unknown or carries none.
func (w *WorkDispatch) WorkTraceParent(ctx context.Context) (traceID seam.OpaqueID, parentUnitID string, ok bool) {
	origin, err := w.loadOrigin(ctx)
	if err != nil || origin.traceID == "" {
		return "", "", false
	}
	return origin.traceID, origin.parentUnitID, true
}

func (w *WorkDispatch) loadOrigin(ctx context.Context) (out dispatchOrigin, err error) {
	return loadOriginForIdentity(ctx, w.producer.identity, w.command.WorkOriginID)
}

func loadOriginForIdentity(_ context.Context, identity seam.WorkProducerIdentity, originID seam.OpaqueID) (out dispatchOrigin, err error) {
	work.mu.Lock()
	entry, ok := work.origins[originID]
	work.mu.Unlock()
	if !ok {
		slog.Debug("work origin not found", "module", "conversation", "work_origin_id", originID, "known", ok)
		return out, conversationMissing("work_origin_missing")
	}
	if entry.producer != identity {
		return out, admissionProtocol("work_origin_producer_mismatch", "The work origin belongs to a different producer.")
	}
	return entry.origin, nil
}

func (w *WorkDispatch) replay(ctx context.Context) (*seam.Accepted, error) {
	if err := w.pendingWorkRequestError(); err != nil {
		return nil, err
	}
	sequence := normalizedWorkSequence(w.command.Sequence)
	stored, _, found, err := readWorkInvocationSequence(ctx, w.command.WorkOriginID, sequence)
	if err != nil {
		return nil, err
	}
	if !found {
		return nil, nil // not an invocation this process holds: new work
	}
	requested, marshalErr := json.Marshal(w.command)
	if marshalErr != nil {
		return nil, admissionProtocol("work_replay_request", "The requested work cannot be qualified for replay.")
	}
	if string(requested) != stored.CommandJSON {
		return nil, admissionConflict("work_replay_changed", "The work origin already has a different accepted request.")
	}
	w.store.log.Info("conversation.work.dispatch_replayed", "module", "conversation", "work_origin_id", w.command.WorkOriginID, "invocation_id", stored.Invocation.InvocationID, "operation_id", stored.Invocation.Accepted.OperationID, "outcome", "replayed")
	return &stored.Invocation.Accepted, nil
}

// message.SendWork reads the durable trace parent through this method.
var _ interface {
	WorkTraceParent(context.Context) (seam.OpaqueID, string, bool)
} = (*WorkDispatch)(nil)
