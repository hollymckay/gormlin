package conversation

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/jeffpierce/gormlin/internal/seam"
)

const MessageWorkProducerKind = seam.MessageWorkProducerKind

// OpenMessageWorkProducer reconstructs the real accepted parent operation as
// an owning resource. Only trusted host code supplies operationID; no page port
// constructs this capability. Its resource revision is immutable revision 1.
func (s *Store) OpenMessageWorkProducer(ctx, lifetime context.Context, operationID seam.OpaqueID) (*WorkProducer, seam.WorkProducerIdentity, seam.Accepted, error) {
	var identity seam.WorkProducerIdentity
	var accepted seam.Accepted
	if !boundedIdentity(string(operationID), 512) {
		return nil, identity, accepted, producerUnavailable("message_producer_operation")
	}
	identity, accepted, err := readMessageWorkResource(ctx, operationID)
	if err != nil {
		return nil, identity, accepted, err
	}
	validator := func(context.Context, seam.WorkProducerIdentity, int64) error { return nil }
	producer, err := s.NewWorkProducer(lifetime, identity, validator)
	if producer != nil {
		producer.operatorGrant = accepted.OperatorGrant.Clone()
	}
	return producer, identity, accepted, err
}

func readMessageWorkResource(ctx context.Context, operationID seam.OpaqueID) (identity seam.WorkProducerIdentity, accepted seam.Accepted, err error) {
	in, ok := dispatchIntentFor(string(operationID))
	if !ok {
		return identity, accepted, producerUnavailable("message_operation_not_in_process")
	}
	conversationID := seam.OpaqueID(in.ConversationID)
	if len(in.AcceptedJSON) > maxJournalPayload {
		return identity, accepted, admissionProtocol("message_producer_bounds", "The parent acceptance exceeds its read bound.")
	}
	if err = json.Unmarshal([]byte(in.AcceptedJSON), &accepted); err != nil {
		return identity, accepted, admissionProtocol("message_producer_acceptance", "The parent acceptance is unreadable.")
	}
	accepted.OperatorGrant = in.Accepted.OperatorGrant.Clone()
	principal, err := conversationPrincipalID(ctx)
	if err != nil {
		return identity, accepted, err
	}
	files, err := settledFiles()
	if err != nil {
		return identity, accepted, err
	}
	var root ConversationRoot
	found, err := files.ReadFact(ctx, in.ConversationID, factRoot, &root)
	if err != nil {
		return identity, accepted, err
	}
	if !found {
		// Archived or deleted since the turn: say so, not "invalid capability" from an empty owner.
		return identity, accepted, catalogError(seam.CodeConversationMissing, "message_producer_conversation_missing", "The parent conversation has no saved owner.")
	}
	standing := seam.OpaqueID(root.StandingAgentID)
	identity = seam.WorkProducerIdentity{Kind: MessageWorkProducerKind, ResourceID: operationID, PrincipalID: principal, StandingAgentID: standing, ConversationID: conversationID}
	return identity, accepted, nil
}

// OpenChildMessageProducer grants inspection/control to a later accepted turn
// in the SAME parent conversation and principal; it restores the child's
// original producer resource, never the new calling operation as owner.
func (s *Store) OpenChildMessageProducer(ctx, lifetime context.Context, callerOperation, originID seam.OpaqueID) (*WorkProducer, seam.WorkProducerIdentity, error) {
	if !boundedIdentity(string(originID), 512) {
		return nil, seam.WorkProducerIdentity{}, producerUnavailable("child_origin_identity")
	}
	if s.homes == nil || s.homes.Jobs == nil {
		return nil, seam.WorkProducerIdentity{}, producerUnavailable("child_assignment_unavailable")
	}
	st, err := s.childStateEntry()
	if err != nil {
		return nil, seam.WorkProducerIdentity{}, err
	}
	if admission, live := s.liveChildStopAdmission(st, originID); live {
		return s.openLiveChildMessageProducer(ctx, lifetime, callerOperation, admission)
	}
	_, caller, _, err := s.openQualifiedChildCaller(ctx, lifetime, callerOperation)
	if err != nil {
		return nil, seam.WorkProducerIdentity{}, err
	}
	job, archived, err := s.homes.Jobs.ReadRetained(string(originID))
	if err != nil {
		return nil, seam.WorkProducerIdentity{}, fmt.Errorf("read retained child assignment: %w", err)
	}
	if archived {
		return nil, seam.WorkProducerIdentity{}, admissionConflict("child_archived_recovery", "The child assignment is archived. Unarchive it before requesting child control.")
	}
	var record childOriginRecord
	if job.Kind != childJobKind || json.Unmarshal(job.Body, &record) != nil {
		return nil, seam.WorkProducerIdentity{}, producerUnavailable("child_assignment_unreadable")
	}
	wanted := record.Admission.Producer
	if known, kind, readErr := readWorkOriginProducer(ctx, originID); readErr == nil && (kind != "child" || known != wanted) {
		return nil, wanted, producerUnavailable("child_original_producer_changed")
	}
	if !childMessageCallerMatches(caller, record.Admission) {
		return nil, wanted, producerUnavailable("child_parent_scope")
	}
	producer, reopened, _, err := s.openQualifiedChildCaller(ctx, lifetime, wanted.ResourceID)
	if err != nil {
		return nil, wanted, err
	}
	if reopened != wanted {
		return nil, wanted, producerUnavailable("child_original_producer_changed")
	}
	return producer, wanted, nil
}

// openQualifiedChildCaller verifies the process-local accepted actor rather
// than treating a reconstructed resource ID as proof of its principal.
func (s *Store) openQualifiedChildCaller(ctx, lifetime context.Context, operation seam.OpaqueID) (*WorkProducer, seam.WorkProducerIdentity, seam.Accepted, error) {
	producer, identity, accepted, err := s.OpenMessageWorkProducer(ctx, lifetime, operation)
	if err != nil {
		return nil, identity, accepted, err
	}
	actual, origin, err := readAcceptedDispatch(ctx, operation)
	if err != nil {
		return nil, identity, accepted, err
	}
	if err := qualifyChildMessageAcceptance(accepted, actual, origin, identity); err != nil {
		return nil, identity, accepted, err
	}
	return producer, identity, actual, nil
}

func qualifyChildMessageAcceptance(accepted, actual seam.Accepted, origin seam.AcceptedOrigin, identity seam.WorkProducerIdentity) error {
	if accepted.SchemaVersion != actual.SchemaVersion || accepted.State != actual.State || accepted.OperationID != actual.OperationID ||
		accepted.CommandID != actual.CommandID || accepted.ReceiptID != actual.ReceiptID || accepted.MessageID != actual.MessageID ||
		accepted.ConversationID != actual.ConversationID || accepted.StandingAgentID != actual.StandingAgentID || accepted.ConversationHeadID != actual.ConversationHeadID ||
		accepted.ExpectedConversationGeneration != actual.ExpectedConversationGeneration ||
		actual.ConversationID != identity.ConversationID || actual.StandingAgentID != identity.StandingAgentID {
		return producerUnavailable("child_caller_acceptance_changed")
	}
	principal := origin.Endpoint.PrincipalID
	if origin.Kind == "work" && origin.Work != nil {
		principal = origin.Work.Producer.PrincipalID
		if origin.Endpoint.PrincipalID != "" && origin.Endpoint.PrincipalID != principal {
			return producerUnavailable("child_caller_principal")
		}
	}
	if principal == "" || principal != identity.PrincipalID {
		return producerUnavailable("child_caller_principal")
	}
	return nil
}

// ReadMessageWorkOrigin returns the exact accepted work origin attached to a
// message operation. Trusted host continuations use it to preserve parent
// provenance; callers cannot mint this identity from page JSON.
func (s *Store) ReadMessageWorkOrigin(_ context.Context, operationID seam.OpaqueID) (seam.OpaqueID, error) {
	in, ok := dispatchIntentFor(string(operationID))
	if !ok {
		return "", errors.New("conversation: message operation is not in process")
	}
	var origin struct {
		Origin *seam.AcceptedOrigin `json:"origin"`
	}
	if err := json.Unmarshal([]byte(in.OriginJSON), &origin); err != nil || origin.Origin == nil || origin.Origin.Work == nil || origin.Origin.Work.WorkOriginID == "" {
		return "", errors.New("conversation: message operation has no accepted work origin")
	}
	return origin.Origin.Work.WorkOriginID, nil
}
