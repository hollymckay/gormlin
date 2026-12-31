package conversation

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"

	"github.com/jeffpierce/gormlin/internal/seam"
)

// workInvocationStored is one recorded work invocation. The lifecycle fields
// of Invocation (state, active, effect and terminal times) are read from the
// dispatch that carries it; everything else was recorded at admission.
type workInvocationStored struct {
	Invocation                                         seam.WorkInvocation
	CommandJSON, AcceptedJSON, OriginJSON, OperationID string
}

func readWorkInvocation(ctx context.Context, originID seam.OpaqueID) (out workInvocationStored, err error) {
	return readInvocation(ctx, originID, false, "")
}

func readLatestWorkInvocation(ctx context.Context, originID seam.OpaqueID, _ ...*TranscriptFiles) (out workInvocationStored, err error) {
	return readInvocation(ctx, originID, true, "")
}

func readExactWorkInvocation(ctx context.Context, originID, operation seam.OpaqueID, _ ...*TranscriptFiles) (out workInvocationStored, err error) {
	if operation == "" {
		return out, admissionProtocol("invocation_operation", "An exact work operation is required.")
	}
	return readInvocation(ctx, originID, false, operation)
}

func readInvocation(ctx context.Context, originID seam.OpaqueID, latest bool, operation seam.OpaqueID) (out workInvocationStored, err error) {
	work.mu.Lock()
	_, known := work.origins[originID]
	list := append([]workInvocationStored(nil), work.invocations[originID]...)
	work.mu.Unlock()
	if !known || len(list) == 0 {
		return out, conversationMissing("work_invocation_missing")
	}
	switch {
	case operation != "":
		found := false
		for _, candidate := range list {
			if candidate.OperationID == string(operation) {
				out, found = candidate, true
				break
			}
		}
		if !found {
			return out, conversationMissing("work_invocation_missing")
		}
	case latest:
		out = list[len(list)-1]
	default:
		out = list[0]
	}
	dispatch, found, err := joinDispatch(ctx, seam.OpaqueID(out.OperationID))
	if err != nil {
		return workInvocationStored{}, err
	}
	if !found {
		return workInvocationStored{}, admissionProtocol("invocation_dispatch_missing", "The invocation's dispatch is not retained in this process.")
	}
	out.Invocation.State, out.Invocation.Active = dispatch.State, dispatch.Active
	out.Invocation.EffectStartedAt, out.Invocation.TerminalAt = dispatch.EffectStartedAt, dispatch.TerminalAt
	slog.Debug("work invocation read", "module", "conversation", "work_origin_id", originID, "operation_id", out.OperationID,
		"sequence", out.Invocation.Sequence, "state", out.Invocation.State, "latest", latest)
	return out, nil
}

// recordWorkInvocation appends an admitted invocation to its origin's chain.
func recordWorkInvocation(stored workInvocationStored) {
	work.mu.Lock()
	work.invocations[stored.Invocation.WorkOriginID] = append(work.invocations[stored.Invocation.WorkOriginID], stored)
	work.mu.Unlock()
	signalWork(WorkChangeInvocation)
}

func (s *Store) ReadWorkInvocation(ctx context.Context, producer *WorkProducer, originID seam.OpaqueID) (out seam.WorkInvocation, err error) {
	if err = producer.validFor(s); err != nil {
		return out, err
	}
	if !boundedIdentity(string(originID), 512) {
		return out, admissionProtocol("origin_id_shape", "The work origin identity is invalid.")
	}
	if _, err = s.workOriginForRead(originID); err != nil {
		return out, err
	}
	if err = pendingWorkAdmissionError(originID); err != nil {
		return out, err
	}
	stored, err := readWorkInvocation(ctx, originID)
	if err != nil {
		return out, err
	}
	out = stored.Invocation
	err = readOriginalWorkResult(ctx, &stored, s.transcriptFiles)
	if err != nil {
		return out, err
	}
	if stored.Invocation.Result == nil {
		return out, nil
	}
	out = stored.Invocation
	encoded, err := json.Marshal(out)
	if err != nil {
		return out, err
	}
	if len(encoded) > 16<<20 {
		return seam.WorkInvocation{}, admissionProtocol("invocation_bounds", "The invocation exceeds its read bound.")
	}
	return out, nil
}

func readOriginalWorkResult(ctx context.Context, stored *workInvocationStored, _ ...*TranscriptFiles) error {
	result, err := readAcceptedOperationResult(ctx, stored.Invocation.Accepted,
		len(stored.CommandJSON)+len(stored.AcceptedJSON)+len(stored.OriginJSON))
	if err == nil {
		stored.Invocation.Result = result
	}
	return err
}

// readAcceptedOperationResult reads the operation's canonical result frame.
func readAcceptedOperationResult(_ context.Context, accepted seam.Accepted, metadataBytes int, _ ...*TranscriptFiles) (*seam.Result, error) {
	frame, ok := journalFrameFor(accepted.OperationID, "result")
	if !ok {
		return nil, nil
	}
	payload := frame.Payload
	if len(payload) > maxJournalPayload || len(payload)+metadataBytes > 16<<20 {
		return nil, admissionProtocol("result_bounds", "The invocation result exceeds its read bound.")
	}
	var result seam.Result
	if frame.SchemaVersion != seam.SchemaResult || json.Unmarshal(payload, &result) != nil || result.SchemaVersion != seam.SchemaResult {
		return nil, fmt.Errorf("conversation: retained result does not belong to operation %s: %w", accepted.OperationID,
			admissionProtocol("result_association", "The retained result does not belong to this invocation."))
	}
	return &result, nil
}
