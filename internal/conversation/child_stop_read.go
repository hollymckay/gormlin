package conversation

import (
	"context"

	"github.com/jeffpierce/gormlin/internal/seam"
)

func readChildStop(ctx context.Context, producer *WorkProducer, origin seam.OpaqueID) (*seam.ChildStopReceipt, error) {
	if producer == nil || producer.store == nil {
		return nil, producerUnavailable("producer_capability_invalid")
	}
	if !boundedIdentity(string(origin), 512) {
		return nil, admissionProtocol("child_stop_origin", "The child stop origin identity is invalid.")
	}
	if err := producer.validFor(producer.store); err != nil {
		return nil, err
	}
	return readChildStopForIdentity(ctx, producer.store, producer.identity, origin)
}

// childStop returns the pre-admission stop this process recorded for a child.
func (s *Store) childStop(origin seam.OpaqueID) (*seam.ChildStopReceipt, error) {
	st, err := s.children()
	if err != nil {
		return nil, err
	}
	return st.childStopReceipt(origin), nil
}

func (st *childState) childStopReceipt(origin seam.OpaqueID) *seam.ChildStopReceipt {
	st.mu.Lock()
	defer st.mu.Unlock()
	if stop, ok := st.stops[origin]; ok {
		return &stop
	}
	return nil
}

func readChildStopForIdentity(ctx context.Context, s *Store, identity seam.WorkProducerIdentity, origin seam.OpaqueID) (*seam.ChildStopReceipt, error) {
	if !validProducerIdentity(identity) || !boundedIdentity(string(origin), 512) {
		return nil, admissionProtocol("child_stop_origin", "The child stop origin identity is invalid.")
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	st, err := s.children()
	if err != nil {
		return nil, err
	}
	root := st.root
	if err = checkPendingChildCaptureOrigin(root, origin); err != nil {
		return nil, err
	}
	st.mu.Lock()
	_, found := st.origins[origin]
	if !found {
		_, found = st.recoveredOrigins[origin]
	}
	st.mu.Unlock()
	if !found {
		_, found, err = s.coldChild(origin, false)
		if err != nil {
			return nil, err
		}
	}
	if err = checkPendingChildCaptureOrigin(root, origin); err != nil {
		return nil, err
	}
	if !found {
		return nil, conversationMissing("work_origin_missing")
	}
	return readQualifiedChildStopReceipt(ctx, st, identity, origin)
}

func readQualifiedChildStopReceipt(ctx context.Context, st *childState, identity seam.WorkProducerIdentity, origin seam.OpaqueID) (*seam.ChildStopReceipt, error) {
	stop := st.childStopReceipt(origin)
	if stop == nil {
		return nil, nil
	}
	_, invocationErr := readWorkInvocation(ctx, origin)
	if invocationErr == nil {
		return nil, admissionProtocol("child_stop_invocation_present", "A stopped child already has an accepted invocation.")
	}
	if !isWorkInvocationMissing(invocationErr) {
		return nil, invocationErr
	}
	return stop, nil
}
