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

// DelegateGrant replaces what a helper started now is given: the access the
// running turn has at this call, not the one it began with.
func (p *WorkProducer) DelegateGrant(grant *seam.OperatorGrantSnapshot) {
	if grant != nil {
		p.operatorGrant = grant.Clone()
	}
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
	caller, _, err := liveMessageCaller(ctx, callerOperation)
	if err != nil {
		return nil, seam.WorkProducerIdentity{}, err
	}
	var owner seam.WorkProducerIdentity
	if admission, live := s.liveChildStopAdmission(st, originID); live {
		owner = admission.Producer
	} else {
		job, archived, err := s.homes.Jobs.ReadRetained(string(originID))
		if err != nil {
			return nil, owner, fmt.Errorf("read retained child assignment: %w", err)
		}
		if archived {
			return nil, owner, admissionConflict("child_archived_recovery", "The child assignment is archived. Unarchive it before requesting child control.")
		}
		var record childOriginRecord
		if job.Kind != childJobKind || json.Unmarshal(job.Body, &record) != nil {
			return nil, owner, producerUnavailable("child_assignment_unreadable")
		}
		owner = record.Admission.Producer
	}
	if !childOwnerCallerMatches(caller, owner) {
		return nil, owner, producerUnavailable("child_parent_scope")
	}
	producer, err := s.openProducerForIdentity(lifetime, owner)
	return producer, owner, err
}

// openQualifiedChildCaller reads the process's accepted record for the caller
// and returns its capability, identity and acceptance. The record is the
// caller proof; it is not compared with a second copy of itself.
func (s *Store) openQualifiedChildCaller(ctx, lifetime context.Context, operation seam.OpaqueID) (*WorkProducer, seam.WorkProducerIdentity, seam.Accepted, error) {
	identity, accepted, err := liveMessageCaller(ctx, operation)
	if err != nil {
		return nil, identity, accepted, err
	}
	producer, err := s.openProducerForIdentity(lifetime, identity)
	return producer, identity, accepted, err
}

// openProducerForIdentity builds a capability for an identity this Store
// already holds in process: a child assignment's saved owner or the accepted
// caller. The identity addresses the resource; nothing reads it again.
func (s *Store) openProducerForIdentity(lifetime context.Context, identity seam.WorkProducerIdentity) (*WorkProducer, error) {
	return s.NewWorkProducer(lifetime, identity, func(context.Context, seam.WorkProducerIdentity, int64) error { return nil })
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
