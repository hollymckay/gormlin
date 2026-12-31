package conversation

import (
	"context"
	"encoding/json"

	"github.com/jeffpierce/gormlin/internal/childreport"
	"github.com/jeffpierce/gormlin/internal/seam"
)

const (
	childSourceAdmission       = "admission_decision"
	childSourceProvider        = "provider_result"
	childSourceConversation    = "conversation_result"
	childSourceRecovery        = "recovered_completion"
	childSourceRetire          = "recovery_retirement"
	childSourceStop            = "unadmitted_stop"
	childSourceOperatorStop    = "operator_work_stop"
	childSourceNativeAbandon   = "native_local_abandon"
	childSourceOrdinaryAbandon = "ordinary_local_abandon"
)

type childOriginEvidence struct {
	Origin  dispatchOrigin
	Receipt seam.ChildAdmission
}

func (s *Store) readChildOriginEvidence(ctx context.Context, producer *WorkProducer, originID seam.OpaqueID) (childOriginEvidence, error) {
	if producer == nil {
		return childOriginEvidence{}, producerUnavailable("producer_capability_invalid")
	}
	if s != nil {
		st, err := s.children()
		if err != nil {
			return childOriginEvidence{}, err
		}
		st.mu.Lock()
		rec, found := st.origins[originID]
		if !found {
			rec, found = st.recoveredOrigins[originID]
		}
		st.mu.Unlock()
		if !found {
			rec, found, err = s.coldChild(originID, false)
			if err != nil {
				return childOriginEvidence{}, err
			}
		}
		if found {
			adm := rec.Admission
			return childOriginEvidence{Origin: dispatchOrigin{kind: "child", operationID: adm.OperationID, target: adm.Child,
				binding: adm.Binding, routeModel: adm.RouteModel, traceID: adm.TraceID, parentUnitID: adm.ParentUnitID}, Receipt: adm}, nil
		}
	}
	return childOriginEvidence{}, conversationMissing("work_origin_missing")
}

func validateChildResultSource(source seam.ChildResultSource) error {
	if source.Kind != childSourceAdmission && source.Kind != childSourceProvider && source.Kind != childSourceConversation && source.Kind != childSourceRecovery && source.Kind != childSourceRetire && source.Kind != childSourceStop && source.Kind != childSourceOperatorStop && source.Kind != childSourceNativeAbandon && source.Kind != childSourceOrdinaryAbandon && source.Kind != childSourceRestart {
		return admissionProtocol("child_result_source_kind", "The child result source kind is unsupported.")
	}
	if !boundedIdentity(string(source.OperationID), 512) || !boundedIdentity(string(source.ReceiptID), 512) {
		return admissionProtocol("child_result_source_identity", "The child result source identity is incomplete.")
	}
	switch source.Kind {
	case childSourceAdmission:
		if !boundedIdentity(string(source.DecisionCommandID), 512) || source.RecoveryEventID != "" {
			return admissionProtocol("child_result_source_coordinates", "The admission decision source coordinates are invalid.")
		}
	case childSourceProvider, childSourceConversation, childSourceStop, childSourceOperatorStop, childSourceNativeAbandon, childSourceOrdinaryAbandon, childSourceRestart:
		if source.DecisionCommandID != "" || source.RecoveryEventID != "" {
			return admissionProtocol("child_result_source_coordinates", "The provider result source has extra coordinates.")
		}
	case childSourceRecovery:
		if !boundedIdentity(string(source.RecoveryEventID), 512) || source.DecisionCommandID != "" {
			return admissionProtocol("child_result_source_coordinates", "The recovery source coordinates are invalid.")
		}
	case childSourceRetire:
		if !boundedIdentity(string(source.RecoveryEventID), 512) || source.DecisionCommandID != "" {
			return admissionProtocol("child_result_source_coordinates", "The recovery retirement source coordinates are invalid.")
		}
	}
	return nil
}

func resolveChildOutcome(ctx context.Context, producer *WorkProducer, originID seam.OpaqueID, source seam.ChildResultSource) (seam.ChildResultObservation, error) {
	var out seam.ChildResultObservation
	if err := validateChildResultSource(source); err != nil {
		return out, err
	}
	if producer == nil || originID == "" || !boundedIdentity(string(originID), 512) {
		return out, admissionProtocol("child_result_origin", "The child result origin identity is invalid.")
	}
	if producer.store == nil {
		return out, producerUnavailable("producer_store_missing")
	}
	evidence, err := producer.store.readChildOriginEvidence(ctx, producer, originID)
	if err != nil {
		return out, err
	}
	out.SchemaVersion, out.ChildWorkOriginID = seam.ChildResultSchema, originID
	out.Producer, out.Child, out.Parent = producer.identity, evidence.Receipt.Child, evidence.Receipt.Destination
	out.Source = source
	switch source.Kind {
	case childSourceAdmission:
		err = resolveAdmissionDecision(ctx, producer, evidence, &out)
	case childSourceProvider:
		err = resolveProviderResult(ctx, producer, evidence, &out)
	case childSourceConversation:
		err = resolveConversationResult(ctx, producer, &out)
	case childSourceRecovery:
		err = resolveRecoveredCompletion(ctx, producer, evidence, &out)
	case childSourceRetire:
		err = resolveRecoveryRetirement(ctx, producer, evidence, &out)
	case childSourceNativeAbandon:
		err = resolveNativeAbandonChild(ctx, evidence, &out)
	case childSourceOrdinaryAbandon:
		err = resolveOrdinaryOrphanReleaseChild(ctx, evidence, &out)
	case childSourceStop:
		err = resolveChildStop(ctx, producer, &out)
	case childSourceOperatorStop:
		err = resolveOperatorWorkStop(ctx, producer, &out)
	case childSourceRestart:
		err = resolveRestartInterrupted(ctx, producer, &out)
	}
	if err != nil {
		return seam.ChildResultObservation{}, err
	}
	encoded, err := json.Marshal(out)
	if err != nil || len(encoded) > 16<<20 {
		return seam.ChildResultObservation{}, admissionProtocol("child_result_bounds", "The child result observation exceeds its read bound.")
	}
	return out, nil
}

func resolveAdmissionDecision(ctx context.Context, producer *WorkProducer, evidence childOriginEvidence, out *seam.ChildResultObservation) error {
	d, err := producer.store.ReadWorkAdmissionDecision(ctx, producer, out.ChildWorkOriginID, out.Source.DecisionCommandID)
	if err != nil {
		return err
	}
	out.DecisionID, out.Outcome, out.Error, out.Hold = d.DecisionID, d.Outcome, d.Observation.Error, d.Observation.Hold
	out.SourceObservedAt = d.CreatedAt
	if out.SourceObservedAt.IsZero() || !validChildOutcome(out.Outcome) {
		return admissionProtocol("child_result_decision_outcome", "The admission decision outcome is incomplete.")
	}
	return nil
}

func resolveProviderResult(ctx context.Context, producer *WorkProducer, evidence childOriginEvidence, out *seam.ChildResultObservation) error {
	stored, err := readChildSourceInvocation(ctx, evidence, out.Source)
	if err == nil {
		if err := readOriginalWorkResult(ctx, &stored, producer.store.transcriptFiles); err != nil {
			return err
		}
	} else if !isWorkInvocationMissing(err) && admissionErrorCause(err) != "invocation_dispatch_missing" {
		return err
	}
	// The transcript commit can survive both a restart and a missing in-memory frame.
	if stored.Invocation.Result == nil {
		result, invocation, err := producer.store.readColdChildProviderResult(ctx, out.ChildWorkOriginID, out.Source)
		if err != nil {
			return err
		}
		stored.Invocation.InvocationID, stored.Invocation.Result = invocation, &result
	}
	result := stored.Invocation.Result
	out.InvocationID, out.OriginalOperationID = stored.Invocation.InvocationID, result.OperationID
	out.Outcome, out.Response, out.Error = result.Outcome, result.Response, result.Error
	interruptIfHostShutdown(out)
	if err = setChildFinalReport(out, result); err != nil {
		return err
	}
	out.SourceObservedAt = result.CreatedAt
	if out.SourceObservedAt.IsZero() || !validChildOutcome(out.Outcome) {
		return admissionProtocol("child_result_provider_outcome", "The provider result outcome is incomplete.")
	}
	return nil
}

// setChildFinalReport applies the same canonical report selection to original
// invocations and subsequent conversation turns. An unavailable native report
// remains explicit: neither path may substitute commentary for the final answer.
func setChildFinalReport(out *seam.ChildResultObservation, result *seam.Result) error {
	report := result.FinalAssistantReport
	if report == nil && result.ActualBinding != nil && result.ActualBinding.ExecutionMode == seam.ExecutionModeNativeAgent {
		// A native result without a qualified final phase must not fall back to
		// commentary or text ordering.
		report = &seam.AssistantReportReference{Kind: seam.AssistantReportUnavailable}
	}
	out.FinalAssistantReport = cloneAssistantReportReference(report)
	out.FinalAssistantContent = nil
	if result.FinalAssistantReport != nil {
		content, err := childreport.AssistantReportContent(result)
		if err != nil {
			return admissionProtocol("child_result_report_reference", "The canonical child final-report reference does not resolve to retained content.")
		}
		out.FinalAssistantContent = content
	}
	return nil
}

func validChildOutcome(outcome seam.Outcome) bool {
	switch outcome {
	case seam.OutcomeCompleted, seam.OutcomeFailed, seam.OutcomeCancelled, seam.OutcomeHeld, seam.OutcomeInterrupted:
		return true
	default:
		return false
	}
}
