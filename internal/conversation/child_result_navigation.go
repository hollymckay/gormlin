package conversation

import (
	"context"

	"github.com/jeffpierce/gormlin/internal/seam"
)

// ReadChildResultNavigation authorizes a host's request against the publication
// this process made. It never trusts a transcript payload as an authority source.
func (s *Store) ReadChildResultNavigation(ctx context.Context, request seam.ChildResultNavigationRequest) (seam.ChildResultNavigation, error) {
	var out seam.ChildResultNavigation
	if s == nil || s.homes == nil || !boundedIdentity(string(request.ResultID), 512) || !boundedIdentity(string(request.ParentConversationID), 512) || !boundedIdentity(string(request.ParentMessageID), 512) {
		return out, admissionProtocol("child_navigation_identity", "The child result navigation identity is invalid.")
	}
	producer, err := s.navigationProducer(request.ResultID)
	if err != nil {
		return out, err
	}
	// Navigation reads only the small observation: it names the publication,
	// so the whole run an earlier process captured need not be restored here.
	v, err := readChildSnapshot(ctx, producer, request.ResultID)
	if err != nil {
		return out, err
	}
	obs := v.obs
	publication, err := s.readChildPublication(ctx, producer, request.ResultID)
	if err != nil {
		return out, err
	}
	parentMessage, parentErr := s.parentWakeMessageID(ctx, producer, publication.Wake.WorkOriginID)
	if parentErr != nil && s.transcriptFiles != nil {
		// The in-process wake ends with the host; the parent transcript's
		// committed user message keeps the inbox item it was sent with.
		id, found, readErr := s.transcriptFiles.committedInboxMessageID(ctx, string(publication.Wake.Destination.ConversationID), publication.Wake.WorkOriginID)
		if readErr != nil {
			return out, readErr
		}
		if found {
			parentMessage, parentErr = id, nil
		}
	}
	if parentErr != nil {
		return out, parentErr
	}
	if request.ParentConversationID != publication.Wake.Destination.ConversationID || request.ParentMessageID != parentMessage {
		return out, admissionProtocol("child_navigation_parent", "The published child result is not attached to the requested parent message.")
	}
	return seam.ChildResultNavigation{SchemaVersion: seam.ChildResultNavigationSchema, ResultID: obs.ResultID, ResultReceiptID: obs.ReceiptID, ChildWorkOriginID: obs.ChildWorkOriginID, Child: obs.Child, Parent: obs.Parent, ParentMessageID: parentMessage, SourceOperationID: obs.Source.OperationID, SourceReceiptID: obs.Source.ReceiptID, OriginalOperationID: obs.OriginalOperationID, Publication: publication}, nil
}

func (s *Store) ReadChildResultObservation(ctx context.Context, request seam.ChildResultObservationRequest) (seam.ChildResultObservation, error) {
	var out seam.ChildResultObservation
	if s == nil || s.homes == nil || !boundedIdentity(string(request.ResultID), 512) {
		return out, admissionProtocol("child_observation_identity", "The child result observation identity is invalid.")
	}
	producer, err := s.navigationProducer(request.ResultID)
	if err != nil {
		return out, err
	}
	out, err = readChildResult(ctx, producer, request.ResultID)
	if err != nil || !request.IncludeRun {
		return out, err
	}
	return s.withChildRun(ctx, out), nil
}

func (s *Store) parentWakeMessageID(ctx context.Context, producer *WorkProducer, origin seam.OpaqueID) (seam.OpaqueID, error) {
	delivery, err := readInboxWake(ctx, producer, origin, producer.store.transcriptFiles)
	if err != nil {
		return "", err
	}
	if delivery.Accepted == nil {
		return "", conversationMissing("child_navigation_parent_not_admitted")
	}
	return delivery.Accepted.MessageID, nil
}

// navigationProducer rebuilds the producer scope of the child that captured a
// result, from the result and the child's admission.
func (s *Store) navigationProducer(resultID seam.OpaqueID) (*WorkProducer, error) {
	root, err := s.childCapturePendingRoot()
	if err != nil {
		return nil, err
	}
	if err = checkPendingChildCaptureResult(root, resultID); err != nil {
		return nil, err
	}
	st, err := s.children()
	if err != nil {
		return nil, err
	}
	st.mu.Lock()
	obs, ok := st.results[resultID]
	rec, known := st.origins[obs.ChildWorkOriginID]
	if !known {
		rec, known = st.recoveredOrigins[obs.ChildWorkOriginID]
	}
	st.mu.Unlock()
	if err = checkPendingChildCaptureResult(root, resultID); err != nil {
		return nil, err
	}
	if !ok {
		return nil, conversationMissing("child_result_missing")
	}
	if !known {
		return nil, admissionProtocol("child_navigation_origin", "The published result is not owned by a child origin.")
	}
	identity := rec.Admission.Producer
	if !validProducerIdentity(identity) || obs.Producer != identity {
		return nil, admissionProtocol("child_navigation_producer", "The child result producer identity is invalid.")
	}
	return &WorkProducer{store: s, lifetime: context.Background(), identity: identity, validator: func(context.Context, seam.WorkProducerIdentity, int64) error { return nil }}, nil
}
